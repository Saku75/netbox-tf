# A device keyed by its serial number: if a device with this serial already
# exists in NetBox (e.g. created by an intake process), it is adopted and its
# properties are synced in place instead of creating a duplicate.
resource "netbox_dcim_device" "edge01" {
  identity_field = "serial"

  serial      = "FOC2345X0AB"
  name        = "edge01.fra"
  status      = "active"
  site        = netbox_dcim_site.fra1.id
  role        = netbox_dcim_device_role.edge.id
  device_type = netbox_dcim_device_type.c9300.id
  tags        = ["managed-by-terraform"]

  custom_fields = jsonencode({
    owner = "network-team"
  })

  # Destroy only forgets the device; NetBox keeps it.
  retain_on_delete = true
}

resource "netbox_dcim_site" "fra1" {
  name = "FRA1"
  slug = "fra1"
}

resource "netbox_dcim_device_role" "edge" {
  name = "Edge Router"
  slug = "edge-router"
}

resource "netbox_dcim_manufacturer" "cisco" {
  name = "Cisco"
  slug = "cisco"
}

resource "netbox_dcim_device_type" "c9300" {
  manufacturer = netbox_dcim_manufacturer.cisco.id
  model        = "Catalyst 9300"
  slug         = "c9300"
}
