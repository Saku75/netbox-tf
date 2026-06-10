# Terraform Provider for NetBox

A Terraform provider that covers the **entire NetBox REST API**, generated from
NetBox's own OpenAPI schema. It currently targets **NetBox 4.6.2** and exposes
**125 managed resources** and **262 data sources** spanning every NetBox app:
`dcim`, `ipam`, `circuits`, `virtualization`, `tenancy`, `vpn`, `wireless`,
`extras`, `users` and `core`.

Its signature feature is **configurable object identity**: any resource can be
keyed by an attribute of your choice (e.g. a device's `serial`) instead of
NetBox's internal numeric ID — ideal for synchronizing properties onto objects
that are provisioned by other systems.

## Why not the official Go SDK?

The official [`go-netbox`](https://github.com/netbox-community/go-netbox) SDK
tracks NetBox releases with significant lag (v4.3.0 as of this writing, while
NetBox is at 4.6.x). Instead, this provider vendors the NetBox OpenAPI schema
(`api/openapi.json`) and generates a resource catalog from it
(`internal/provider/catalog.json`). A small generic engine built on the
[Terraform Plugin Framework](https://developer.hashicorp.com/terraform/plugin/framework)
drives all CRUD operations from that catalog, so:

* coverage is complete by construction — every object type in the schema
  becomes a resource and two data sources, and
* tracking a new NetBox release is a one-command regeneration, not a rewrite.

## Installation

```hcl
terraform {
  required_providers {
    netbox = {
      source = "saku75/netbox"
    }
  }
}

provider "netbox" {
  server_url = "https://netbox.example.com" # or NETBOX_SERVER_URL / NETBOX_URL
  api_token  = var.netbox_token             # or NETBOX_API_TOKEN / NETBOX_TOKEN
}
```

Both classic v1 tokens (`Token` header) and NetBox 4.5+ v2 tokens
(`nbt_...`, sent as `Bearer`) are detected automatically.

## Resource naming

Every NetBox object type maps mechanically to Terraform names:

| NetBox endpoint | Resource | Data sources |
|---|---|---|
| `/api/dcim/devices/` | `netbox_dcim_device` | `netbox_dcim_device`, `netbox_dcim_device_list` |
| `/api/ipam/ip-addresses/` | `netbox_ipam_ip_address` | `netbox_ipam_ip_address`, `netbox_ipam_ip_address_list` |
| `/api/virtualization/virtual-machines/` | `netbox_virtualization_virtual_machine` | … | 

Attribute conventions:

* **Relations** (foreign keys) hold the numeric ID of the related object:
  `site = netbox_dcim_site.fra1.id`. Many-to-many relations are sets of IDs.
* **Tags** are sets of tag names: `tags = ["prod", "edge"]` (the tags must
  already exist, e.g. via `netbox_extras_tag`).
* **Choices** (status, type, …) are plain strings validated against the
  NetBox enum.
* **Free-form JSON** (`custom_fields`, `local_context_data`, cable
  terminations, …) are JSON strings: `custom_fields = jsonencode({ owner = "noc" })`.
* A few attribute names are reserved by Terraform and renamed: a circuit's
  `provider` is `provider_id` (the API name is unchanged on the wire).
* Read-only bookkeeping fields (`url`, `display`, `created`, `last_updated`)
  are omitted.

## Identity by arbitrary attribute (sync by serial)

By default Terraform tracks NetBox objects by their numeric ID. Set
`identity_field` to key a resource by any unique, filterable attribute
instead:

```hcl
resource "netbox_dcim_device" "edge01" {
  identity_field = "serial"

  serial      = "FOC2345X0AB"
  name        = "edge01.fra"
  status      = "active"
  site        = netbox_dcim_site.fra1.id
  role        = netbox_dcim_device_role.edge.id
  device_type = netbox_dcim_device_type.c9300.id

  retain_on_delete = true
}
```

Semantics:

* **Create** first looks the object up by `serial`. If a device with that
  serial already exists (say, created by your DCIM intake process), it is
  **adopted and updated in place** — properties are synced onto it, no
  duplicate is created. If none exists, it is created.
* **Read/refresh** re-resolves the object by serial, so the binding survives
  the object being deleted and re-created out-of-band with a new numeric ID.
* **Changing the identity value** (`serial = "..."`) means addressing a
  *different* physical object, so Terraform plans a **replacement**.
* **Import** works by identity too: `terraform import netbox_dcim_device.edge01 'serial=FOC2345X0AB'`
  (numeric IDs also still work).
* `retain_on_delete = true` makes `terraform destroy` forget the object
  without deleting it from NetBox — useful when Terraform only synchronizes
  properties but does not own the object's lifecycle.

To apply an identity field fleet-wide, set it once on the provider:

```hcl
provider "netbox" {
  # every netbox_dcim_device in this configuration is keyed by serial
  default_identity_fields = {
    netbox_dcim_device = "serial"
  }
}
```

The identity attribute must be unique among the objects you manage and must
be supported as an exact-match list filter by the NetBox API (e.g. `serial`,
`name`, `slug`, `asset_tag`, `cid`, `vid`, `username`). Lookups are verified
client-side: if the server ignores the filter or the value matches more than
one object, you get an explicit error instead of silent adoption of the wrong
object.

## Clearing optional attributes

Writable attributes are `Optional + Computed` so NetBox-side defaults flow
into state. Like in most Terraform providers, *removing* such an attribute
from configuration keeps its current remote value. To explicitly null a field
out, list it in `clear_fields`:

```hcl
resource "netbox_ipam_ip_address" "vip" {
  address      = "192.0.2.10/24"
  clear_fields = ["tenant", "vrf"] # set to null in NetBox on apply
}
```

## Data sources

Single-object lookup (must match exactly one object — by `id`, by any
filterable attribute, or by arbitrary `match` filters):

```hcl
data "netbox_dcim_device" "spine1" {
  serial = "9XKJ0142"
}

data "netbox_dcim_device" "by_filters" {
  match = {
    name    = "spine1"
    site_id = tostring(netbox_dcim_site.fra1.id)
  }
}
```

List lookup with NetBox filters:

```hcl
data "netbox_dcim_device_list" "edge_fra" {
  filters     = { role = "edge", status = "active" }
  extra_query = "site_id=1&site_id=2" # repeated params if you need them
  limit       = 0                     # 0 = all matches
}

output "edge_names" {
  value = [for d in data.netbox_dcim_device_list.edge_fra.items : d.name]
}
```

## Tracking a new NetBox release

1. Fetch the OpenAPI schema for your NetBox version into `api/openapi.json`.
   From a running instance:

   ```sh
   curl -H "Authorization: Token $NETBOX_API_TOKEN" \
        "https://netbox.example.com/api/schema/?format=json" -o api/openapi.json
   ```

2. Regenerate the catalog and rebuild:

   ```sh
   make generate build test
   ```

The generator prints a report of skipped endpoints and renamed attributes.
The provider also compares its catalog version against the server's
`/api/status/` at configure time and warns on skew (disable with
`skip_version_check = true`).

## Development

```sh
make build      # compile the provider
make generate   # regenerate internal/provider/catalog.json from api/openapi.json
make test       # unit tests (no NetBox required)
make testacc    # acceptance tests against a live NetBox
make docs       # regenerate registry documentation
```

Acceptance tests need a disposable NetBox instance and these variables:

```sh
export NETBOX_SERVER_URL=http://127.0.0.1:8000
export NETBOX_API_TOKEN=...   # superuser token
make testacc
```

The test suite covers, against a real NetBox: CRUD + import on plain
resources, identity-based adoption/replacement/import on devices, tag and
custom-field round-trips, `clear_fields`, `retain_on_delete`, data sources,
and a broad multi-app smoke configuration.

### Repository layout

```
api/openapi.json               vendored NetBox OpenAPI schema (input)
tools/generate/                OpenAPI -> catalog generator
internal/meta/                 catalog model shared by generator and engine
internal/provider/catalog.json generated resource catalog (embedded)
internal/provider/             generic resource/data-source engine
internal/nbclient/             minimal NetBox REST client
```

## Known limitations

* Removing an optional attribute from configuration keeps its remote value
  (use `clear_fields` to null it explicitly).
* Values that NetBox normalizes server-side (e.g. MAC address case) should be
  written in normalized form, or refresh will show drift.
* Complex nested writables (cable `a_terminations`/`b_terminations`,
  custom field `extra_choices`, …) are JSON strings rather than typed blocks.
* Bulk endpoints, the briefcase/scripts endpoints and RQ task management are
  out of scope; read-only endpoints (jobs, object changes, …) are exposed as
  data sources only.
