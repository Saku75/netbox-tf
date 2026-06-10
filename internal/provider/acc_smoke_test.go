package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// TestAccBroadSmoke applies a configuration spanning many NetBox apps in one
// graph to exercise the generated catalog widely: relations, choices, tags,
// custom fields, renamed reserved attributes (circuits provider -> provider_id),
// write-only attributes (user password) and JSON attributes.
func TestAccBroadSmoke(t *testing.T) {
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { accPreCheck(t) },
		ProtoV6ProviderFactories: protoFactories,
		Steps: []resource.TestStep{
			{
				Config: `
# --- tenancy ---
resource "netbox_tenancy_tenant" "t" {
  name = "smoke-tenant"
  slug = "smoke-tenant"
}

# --- dcim topology ---
resource "netbox_dcim_region" "r" {
  name = "smoke-region"
  slug = "smoke-region"
}

resource "netbox_dcim_site" "s" {
  name   = "smoke-site"
  slug   = "smoke-site"
  region = netbox_dcim_region.r.id
  tenant = netbox_tenancy_tenant.t.id
}

resource "netbox_dcim_rack" "rack" {
  name     = "smoke-rack"
  site     = netbox_dcim_site.s.id
  status   = "active"
  u_height = 42
}

resource "netbox_dcim_platform" "p" {
  name = "smoke-platform"
  slug = "smoke-platform"
}

# --- ipam ---
resource "netbox_ipam_rir" "rir" {
  name = "smoke-rir"
  slug = "smoke-rir"
}

resource "netbox_ipam_aggregate" "agg" {
  prefix = "198.51.100.0/24"
  rir    = netbox_ipam_rir.rir.id
}

resource "netbox_ipam_role" "role" {
  name = "smoke-ipam-role"
  slug = "smoke-ipam-role"
}

resource "netbox_ipam_prefix" "pfx" {
  prefix = "198.51.100.0/26"
  role   = netbox_ipam_role.role.id
  status = "active"
}

resource "netbox_ipam_vlan_group" "vg" {
  name = "smoke-vlan-group"
  slug = "smoke-vlan-group"
}

resource "netbox_ipam_vlan" "vlan" {
  name  = "smoke-vlan"
  vid   = 123
  group = netbox_ipam_vlan_group.vg.id
}

resource "netbox_ipam_route_target" "rt" {
  name = "65000:1234"
}

# --- circuits (reserved-word rename: provider -> provider_id) ---
resource "netbox_circuits_provider" "cp" {
  name = "smoke-carrier"
  slug = "smoke-carrier"
}

resource "netbox_circuits_circuit_type" "ct" {
  name = "smoke-circuit-type"
  slug = "smoke-circuit-type"
}

resource "netbox_circuits_circuit" "c" {
  cid         = "smoke-circuit-1"
  provider_id = netbox_circuits_provider.cp.id
  type        = netbox_circuits_circuit_type.ct.id
  status      = "active"
}

# --- virtualization ---
resource "netbox_virtualization_cluster_type" "vct" {
  name = "smoke-cluster-type"
  slug = "smoke-cluster-type"
}

resource "netbox_virtualization_cluster" "vc" {
  name = "smoke-cluster"
  type = netbox_virtualization_cluster_type.vct.id
}

resource "netbox_virtualization_virtual_machine" "vm" {
  name    = "smoke-vm"
  cluster = netbox_virtualization_cluster.vc.id
  vcpus   = 4
  memory  = 4096
}

# --- extras: custom field consumed by a device ---
resource "netbox_extras_custom_field" "cf" {
  name         = "smoke_cf"
  label        = "Smoke CF"
  type         = "text"
  object_types = ["dcim.device"]
}

resource "netbox_dcim_manufacturer" "m" {
  name = "smoke-mfg"
  slug = "smoke-mfg"
}

resource "netbox_dcim_device_type" "dt" {
  manufacturer = netbox_dcim_manufacturer.m.id
  model        = "smoke-model"
  slug         = "smoke-model"
}

resource "netbox_dcim_device_role" "dr" {
  name = "smoke-role"
  slug = "smoke-role"
}

resource "netbox_dcim_device" "d" {
  name        = "smoke-device"
  device_type = netbox_dcim_device_type.dt.id
  role        = netbox_dcim_device_role.dr.id
  site        = netbox_dcim_site.s.id
  rack        = netbox_dcim_rack.rack.id
  position    = 10.5
  face        = "front"
  tenant      = netbox_tenancy_tenant.t.id
  platform    = netbox_dcim_platform.p.id

  custom_fields = jsonencode({ smoke_cf = "hello" })

  depends_on = [netbox_extras_custom_field.cf]
}

# --- users (write-only password) ---
resource "netbox_users_user" "u" {
  username = "smoke-user"
  password = "Smoke-Passw0rd-123"
}

# --- vpn ---
resource "netbox_vpn_tunnel_group" "tg" {
  name = "smoke-tunnel-group"
  slug = "smoke-tunnel-group"
}

# --- wireless ---
resource "netbox_wireless_wireless_lan_group" "wg" {
  name = "smoke-wlan-group"
  slug = "smoke-wlan-group"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("netbox_dcim_device.d", "id"),
					resource.TestCheckResourceAttr("netbox_dcim_device.d", "position", "10.5"),
					resource.TestCheckResourceAttr("netbox_dcim_device.d", "face", "front"),
					resource.TestCheckResourceAttrPair("netbox_dcim_device.d", "rack", "netbox_dcim_rack.rack", "id"),
					resource.TestCheckResourceAttr("netbox_circuits_circuit.c", "cid", "smoke-circuit-1"),
					resource.TestCheckResourceAttrPair("netbox_circuits_circuit.c", "provider_id", "netbox_circuits_provider.cp", "id"),
					resource.TestCheckResourceAttr("netbox_virtualization_virtual_machine.vm", "vcpus", "4"),
					resource.TestCheckResourceAttrSet("netbox_ipam_aggregate.agg", "id"),
					resource.TestCheckResourceAttr("netbox_users_user.u", "username", "smoke-user"),
					resource.TestCheckResourceAttr("netbox_dcim_device.d", "custom_fields", `{"smoke_cf":"hello"}`),
				),
			},
			{
				// Update across several apps in one go; everything else must
				// plan clean (no perpetual diffs).
				Config: `
resource "netbox_tenancy_tenant" "t" {
  name = "smoke-tenant"
  slug = "smoke-tenant"
}

resource "netbox_dcim_region" "r" {
  name = "smoke-region"
  slug = "smoke-region"
}

resource "netbox_dcim_site" "s" {
  name   = "smoke-site"
  slug   = "smoke-site"
  region = netbox_dcim_region.r.id
  tenant = netbox_tenancy_tenant.t.id
}

resource "netbox_dcim_rack" "rack" {
  name     = "smoke-rack"
  site     = netbox_dcim_site.s.id
  status   = "active"
  u_height = 42
}

resource "netbox_dcim_platform" "p" {
  name = "smoke-platform"
  slug = "smoke-platform"
}

resource "netbox_ipam_rir" "rir" {
  name = "smoke-rir"
  slug = "smoke-rir"
}

resource "netbox_ipam_aggregate" "agg" {
  prefix      = "198.51.100.0/24"
  rir         = netbox_ipam_rir.rir.id
  description = "smoke updated"
}

resource "netbox_ipam_role" "role" {
  name = "smoke-ipam-role"
  slug = "smoke-ipam-role"
}

resource "netbox_ipam_prefix" "pfx" {
  prefix = "198.51.100.0/26"
  role   = netbox_ipam_role.role.id
  status = "reserved"
}

resource "netbox_ipam_vlan_group" "vg" {
  name = "smoke-vlan-group"
  slug = "smoke-vlan-group"
}

resource "netbox_ipam_vlan" "vlan" {
  name  = "smoke-vlan"
  vid   = 123
  group = netbox_ipam_vlan_group.vg.id
}

resource "netbox_ipam_route_target" "rt" {
  name = "65000:1234"
}

resource "netbox_circuits_provider" "cp" {
  name = "smoke-carrier"
  slug = "smoke-carrier"
}

resource "netbox_circuits_circuit_type" "ct" {
  name = "smoke-circuit-type"
  slug = "smoke-circuit-type"
}

resource "netbox_circuits_circuit" "c" {
  cid         = "smoke-circuit-1"
  provider_id = netbox_circuits_provider.cp.id
  type        = netbox_circuits_circuit_type.ct.id
  status      = "decommissioned"
}

resource "netbox_virtualization_cluster_type" "vct" {
  name = "smoke-cluster-type"
  slug = "smoke-cluster-type"
}

resource "netbox_virtualization_cluster" "vc" {
  name = "smoke-cluster"
  type = netbox_virtualization_cluster_type.vct.id
}

resource "netbox_virtualization_virtual_machine" "vm" {
  name    = "smoke-vm"
  cluster = netbox_virtualization_cluster.vc.id
  vcpus   = 8
  memory  = 8192
}

resource "netbox_extras_custom_field" "cf" {
  name         = "smoke_cf"
  label        = "Smoke CF"
  type         = "text"
  object_types = ["dcim.device"]
}

resource "netbox_dcim_manufacturer" "m" {
  name = "smoke-mfg"
  slug = "smoke-mfg"
}

resource "netbox_dcim_device_type" "dt" {
  manufacturer = netbox_dcim_manufacturer.m.id
  model        = "smoke-model"
  slug         = "smoke-model"
}

resource "netbox_dcim_device_role" "dr" {
  name = "smoke-role"
  slug = "smoke-role"
}

resource "netbox_dcim_device" "d" {
  name        = "smoke-device"
  device_type = netbox_dcim_device_type.dt.id
  role        = netbox_dcim_device_role.dr.id
  site        = netbox_dcim_site.s.id
  rack        = netbox_dcim_rack.rack.id
  position    = 10.5
  face        = "front"
  tenant      = netbox_tenancy_tenant.t.id
  platform    = netbox_dcim_platform.p.id

  custom_fields = jsonencode({ smoke_cf = "world" })

  depends_on = [netbox_extras_custom_field.cf]
}

resource "netbox_users_user" "u" {
  username = "smoke-user"
  password = "Smoke-Passw0rd-123"
}

resource "netbox_vpn_tunnel_group" "tg" {
  name = "smoke-tunnel-group"
  slug = "smoke-tunnel-group"
}

resource "netbox_wireless_wireless_lan_group" "wg" {
  name = "smoke-wlan-group"
  slug = "smoke-wlan-group"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("netbox_ipam_prefix.pfx", "status", "reserved"),
					resource.TestCheckResourceAttr("netbox_circuits_circuit.c", "status", "decommissioned"),
					resource.TestCheckResourceAttr("netbox_virtualization_virtual_machine.vm", "vcpus", "8"),
					resource.TestCheckResourceAttr("netbox_dcim_device.d", "custom_fields", `{"smoke_cf":"world"}`),
				),
			},
		},
	})
}
