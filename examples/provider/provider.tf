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

  # Optional: key whole resource types by an attribute instead of the
  # NetBox numeric ID.
  default_identity_fields = {
    netbox_dcim_device = "serial"
  }
}
