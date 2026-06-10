package provider

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/saku75/netbox-tf/internal/nbclient"
)

var protoFactories = map[string]func() (tfprotov6.ProviderServer, error){
	"netbox": providerserver.NewProtocol6WithError(New("test")()),
}

func accPreCheck(t *testing.T) {
	t.Helper()
	if os.Getenv("NETBOX_SERVER_URL") == "" && os.Getenv("NETBOX_URL") == "" {
		t.Fatal("NETBOX_SERVER_URL must be set for acceptance tests")
	}
	if os.Getenv("NETBOX_API_TOKEN") == "" && os.Getenv("NETBOX_TOKEN") == "" {
		t.Fatal("NETBOX_API_TOKEN must be set for acceptance tests")
	}
}

func testClient(t *testing.T) *nbclient.Client {
	t.Helper()
	url := os.Getenv("NETBOX_SERVER_URL")
	if url == "" {
		url = os.Getenv("NETBOX_URL")
	}
	token := os.Getenv("NETBOX_API_TOKEN")
	if token == "" {
		token = os.Getenv("NETBOX_TOKEN")
	}
	c, err := nbclient.New(nbclient.Config{ServerURL: url, APIToken: token})
	if err != nil {
		t.Fatalf("building test client: %v", err)
	}
	return c
}

func TestAccSiteBasic(t *testing.T) {
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { accPreCheck(t) },
		ProtoV6ProviderFactories: protoFactories,
		Steps: []resource.TestStep{
			{
				Config: `
resource "netbox_dcim_site" "test" {
  name = "acc-site-basic"
  slug = "acc-site-basic"
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("netbox_dcim_site.test", "id"),
					resource.TestCheckResourceAttr("netbox_dcim_site.test", "name", "acc-site-basic"),
					// Server-side default must flow back into state.
					resource.TestCheckResourceAttr("netbox_dcim_site.test", "status", "active"),
				),
			},
			{
				Config: `
resource "netbox_dcim_site" "test" {
  name        = "acc-site-basic"
  slug        = "acc-site-basic"
  status      = "planned"
  description = "updated by terraform"
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("netbox_dcim_site.test", "status", "planned"),
					resource.TestCheckResourceAttr("netbox_dcim_site.test", "description", "updated by terraform"),
				),
			},
			{
				ResourceName:      "netbox_dcim_site.test",
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				ResourceName:      "netbox_dcim_site.test",
				ImportState:       true,
				ImportStateId:     "slug=acc-site-basic",
				ImportStateVerify: true,
				// Importing by identity records the identity field in state.
				ImportStateVerifyIgnore: []string{"identity_field"},
			},
		},
	})
}

const deviceTestPrereqs = `
resource "netbox_dcim_manufacturer" "m" {
  name = "acc-mfg"
  slug = "acc-mfg"
}

resource "netbox_dcim_device_type" "dt" {
  manufacturer = netbox_dcim_manufacturer.m.id
  model        = "acc-model"
  slug         = "acc-model"
}

resource "netbox_dcim_device_role" "r" {
  name = "acc-role"
  slug = "acc-role"
}

resource "netbox_dcim_site" "s" {
  name = "acc-device-site"
  slug = "acc-device-site"
}
`

// TestAccDeviceIdentitySerial covers the headline feature: a device resource
// keyed by serial number instead of NetBox's numeric ID. A device that
// already exists in NetBox with the configured serial is adopted (its
// properties synced) instead of duplicated.
func TestAccDeviceIdentitySerial(t *testing.T) {
	var oobDeviceID int64

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { accPreCheck(t) },
		ProtoV6ProviderFactories: protoFactories,
		Steps: []resource.TestStep{
			{
				// Simulate an externally-provisioned device: created via the
				// raw API before Terraform runs, with properties Terraform
				// does not manage yet.
				PreConfig: func() {
					ctx := context.Background()
					c := testClient(t)
					mfg := mustCreate(t, c, "dcim/manufacturers", map[string]any{"name": "oob-mfg", "slug": "oob-mfg"})
					dt := mustCreate(t, c, "dcim/device-types", map[string]any{"manufacturer": mfg, "model": "oob-model", "slug": "oob-model"})
					role := mustCreate(t, c, "dcim/device-roles", map[string]any{"name": "oob-role", "slug": "oob-role"})
					site := mustCreate(t, c, "dcim/sites", map[string]any{"name": "oob-site", "slug": "oob-site"})
					obj, err := c.Create(ctx, "dcim/devices", map[string]any{
						"name": "preexisting-device", "serial": "ACC-SER-001",
						"device_type": dt, "role": role, "site": site, "status": "offline",
					})
					if err != nil {
						t.Fatalf("creating out-of-band device: %v", err)
					}
					id, err := objectID(obj)
					if err != nil {
						t.Fatal(err)
					}
					oobDeviceID = id
				},
				Config: deviceTestPrereqs + `
resource "netbox_dcim_device" "d" {
  identity_field = "serial"
  serial         = "ACC-SER-001"
  name           = "acc-adopted"
  status         = "active"
  device_type    = netbox_dcim_device_type.dt.id
  role           = netbox_dcim_device_role.r.id
  site           = netbox_dcim_site.s.id
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					// The existing device was adopted, not duplicated.
					func(s *terraform.State) error {
						rs, ok := s.RootModule().Resources["netbox_dcim_device.d"]
						if !ok {
							return fmt.Errorf("netbox_dcim_device.d not in state")
						}
						if got, want := rs.Primary.Attributes["id"], fmt.Sprintf("%d", oobDeviceID); got != want {
							return fmt.Errorf("device was not adopted: state id %s, out-of-band id %s", got, want)
						}
						return nil
					},
					resource.TestCheckResourceAttr("netbox_dcim_device.d", "name", "acc-adopted"),
					resource.TestCheckResourceAttr("netbox_dcim_device.d", "status", "active"),
					// Exactly one device with this serial exists in NetBox.
					func(*terraform.State) error {
						results, err := testClient(t).FindByField(context.Background(), "dcim/devices", "serial", "ACC-SER-001")
						if err != nil {
							return err
						}
						if len(results) != 1 {
							return fmt.Errorf("expected exactly 1 device with serial ACC-SER-001, found %d", len(results))
						}
						return nil
					},
				),
			},
			{
				// Plain update keyed by the same serial.
				Config: deviceTestPrereqs + `
resource "netbox_dcim_device" "d" {
  identity_field = "serial"
  serial         = "ACC-SER-001"
  name           = "acc-adopted-renamed"
  status         = "active"
  device_type    = netbox_dcim_device_type.dt.id
  role           = netbox_dcim_device_role.r.id
  site           = netbox_dcim_site.s.id
}`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("netbox_dcim_device.d", plancheck.ResourceActionUpdate),
					},
				},
				Check: resource.TestCheckResourceAttr("netbox_dcim_device.d", "name", "acc-adopted-renamed"),
			},
			{
				// Changing the serial means addressing a different physical
				// device: the resource must be replaced.
				Config: deviceTestPrereqs + `
resource "netbox_dcim_device" "d" {
  identity_field = "serial"
  serial         = "ACC-SER-002"
  name           = "acc-adopted-renamed"
  status         = "active"
  device_type    = netbox_dcim_device_type.dt.id
  role           = netbox_dcim_device_role.r.id
  site           = netbox_dcim_site.s.id
}`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("netbox_dcim_device.d", plancheck.ResourceActionReplace),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("netbox_dcim_device.d", "serial", "ACC-SER-002"),
					func(*terraform.State) error {
						results, err := testClient(t).FindByField(context.Background(), "dcim/devices", "serial", "ACC-SER-001")
						if err != nil {
							return err
						}
						if len(results) != 0 {
							return fmt.Errorf("old device with serial ACC-SER-001 should have been deleted, found %d", len(results))
						}
						return nil
					},
				),
			},
			{
				// Import by identity attribute.
				ResourceName:            "netbox_dcim_device.d",
				ImportState:             true,
				ImportStateId:           "serial=ACC-SER-002",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"identity_field"},
			},
		},
		CheckDestroy: func(*terraform.State) error {
			// Cleanup of the out-of-band prerequisites; the adopted device
			// itself is destroyed by Terraform.
			ctx := context.Background()
			c := testClient(t)
			for _, cleanup := range []struct{ path, field, value string }{
				{"dcim/device-types", "slug", "oob-model"},
				{"dcim/manufacturers", "slug", "oob-mfg"},
				{"dcim/device-roles", "slug", "oob-role"},
				{"dcim/sites", "slug", "oob-site"},
			} {
				results, err := c.FindByField(ctx, cleanup.path, cleanup.field, cleanup.value)
				if err != nil {
					return err
				}
				for _, obj := range results {
					id, err := objectID(obj)
					if err != nil {
						return err
					}
					if err := c.Delete(ctx, cleanup.path, id); err != nil {
						return fmt.Errorf("cleanup %s %s: %w", cleanup.path, cleanup.value, err)
					}
				}
			}
			return nil
		},
	})
}

func mustCreate(t *testing.T, c *nbclient.Client, path string, body map[string]any) int64 {
	t.Helper()
	obj, err := c.Create(context.Background(), path, body)
	if err != nil {
		t.Fatalf("creating %s: %v", path, err)
	}
	id, err := objectID(obj)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestAccRetainOnDelete verifies that destroy leaves the NetBox object in
// place when retain_on_delete is set.
func TestAccRetainOnDelete(t *testing.T) {
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { accPreCheck(t) },
		ProtoV6ProviderFactories: protoFactories,
		Steps: []resource.TestStep{
			{
				Config: `
resource "netbox_extras_tag" "t" {
  name             = "acc-retained-tag"
  slug             = "acc-retained-tag"
  retain_on_delete = true
}`,
				Check: resource.TestCheckResourceAttrSet("netbox_extras_tag.t", "id"),
			},
		},
		CheckDestroy: func(*terraform.State) error {
			ctx := context.Background()
			c := testClient(t)
			results, err := c.FindByField(ctx, "extras/tags", "slug", "acc-retained-tag")
			if err != nil {
				return err
			}
			if len(results) != 1 {
				return fmt.Errorf("expected retained tag to still exist in NetBox, found %d", len(results))
			}
			id, err := objectID(results[0])
			if err != nil {
				return err
			}
			return c.Delete(ctx, "extras/tags", id)
		},
	})
}

// TestAccIPAddressTags exercises tag round-tripping and the relation clear
// sentinel on a VRF.
func TestAccIPAddressTags(t *testing.T) {
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { accPreCheck(t) },
		ProtoV6ProviderFactories: protoFactories,
		Steps: []resource.TestStep{
			{
				Config: `
resource "netbox_extras_tag" "a" {
  name = "acc-tag-a"
  slug = "acc-tag-a"
}

resource "netbox_extras_tag" "b" {
  name = "acc-tag-b"
  slug = "acc-tag-b"
}

resource "netbox_ipam_vrf" "v" {
  name = "acc-vrf"
}

resource "netbox_ipam_ip_address" "ip" {
  address     = "192.0.2.10/24"
  vrf         = netbox_ipam_vrf.v.id
  description = "acceptance ip"
  tags        = [netbox_extras_tag.a.name, netbox_extras_tag.b.name]
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("netbox_ipam_ip_address.ip", "tags.#", "2"),
					resource.TestCheckResourceAttrSet("netbox_ipam_ip_address.ip", "vrf"),
					resource.TestCheckResourceAttr("netbox_ipam_ip_address.ip", "status", "active"),
				),
			},
			{
				// Drop one tag and clear the VRF via clear_fields.
				Config: `
resource "netbox_extras_tag" "a" {
  name = "acc-tag-a"
  slug = "acc-tag-a"
}

resource "netbox_extras_tag" "b" {
  name = "acc-tag-b"
  slug = "acc-tag-b"
}

resource "netbox_ipam_vrf" "v" {
  name = "acc-vrf"
}

resource "netbox_ipam_ip_address" "ip" {
  address      = "192.0.2.10/24"
  clear_fields = ["vrf"]
  description  = "acceptance ip"
  tags         = [netbox_extras_tag.a.name]
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("netbox_ipam_ip_address.ip", "tags.#", "1"),
					resource.TestCheckNoResourceAttr("netbox_ipam_ip_address.ip", "vrf"),
				),
			},
		},
	})
}

// TestAccDataSources verifies single and list data source lookups.
func TestAccDataSources(t *testing.T) {
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { accPreCheck(t) },
		ProtoV6ProviderFactories: protoFactories,
		Steps: []resource.TestStep{
			{
				Config: `
resource "netbox_dcim_site" "ds" {
  name        = "acc-ds-site"
  slug        = "acc-ds-site"
  description = "data source target"
}

data "netbox_dcim_site" "by_slug" {
  slug = netbox_dcim_site.ds.slug
}

data "netbox_dcim_site_list" "all" {
  filters = { slug = netbox_dcim_site.ds.slug }
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair("data.netbox_dcim_site.by_slug", "id", "netbox_dcim_site.ds", "id"),
					resource.TestCheckResourceAttr("data.netbox_dcim_site.by_slug", "description", "data source target"),
					resource.TestCheckResourceAttr("data.netbox_dcim_site_list.all", "items.#", "1"),
					resource.TestCheckResourceAttrPair("data.netbox_dcim_site_list.all", "items.0.id", "netbox_dcim_site.ds", "id"),
				),
			},
		},
	})
}
