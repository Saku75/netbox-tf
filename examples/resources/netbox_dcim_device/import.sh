# Import by NetBox numeric ID
terraform import netbox_dcim_device.edge01 123

# Or import by any usable identity attribute
terraform import netbox_dcim_device.edge01 'serial=FOC2345X0AB'
