package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

// TestProviderSchemas serves the provider in-process and requests the full
// schema, which runs the framework's schema validation across every
// generated resource and data source.
func TestProviderSchemas(t *testing.T) {
	srv, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatalf("creating provider server: %v", err)
	}
	resp, err := srv.GetProviderSchema(context.Background(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatalf("GetProviderSchema: %v", err)
	}
	for _, d := range resp.Diagnostics {
		t.Errorf("diagnostic: %s: %s", d.Summary, d.Detail)
	}
	if len(resp.ResourceSchemas) == 0 || len(resp.DataSourceSchemas) == 0 {
		t.Fatalf("expected schemas, got %d resources / %d data sources",
			len(resp.ResourceSchemas), len(resp.DataSourceSchemas))
	}
	t.Logf("validated %d resource schemas and %d data source schemas (NetBox %s)",
		len(resp.ResourceSchemas), len(resp.DataSourceSchemas), catalog.NetBoxVersion)

	for _, name := range []string{"netbox_dcim_device", "netbox_ipam_ip_address", "netbox_virtualization_virtual_machine"} {
		if _, ok := resp.ResourceSchemas[name]; !ok {
			t.Errorf("expected resource %q in schema", name)
		}
		if _, ok := resp.DataSourceSchemas[name]; !ok {
			t.Errorf("expected data source %q in schema", name)
		}
		if _, ok := resp.DataSourceSchemas[name+"_list"]; !ok {
			t.Errorf("expected data source %q in schema", name+"_list")
		}
	}

	dev := resp.ResourceSchemas["netbox_dcim_device"]
	found := map[string]bool{}
	for _, a := range dev.Block.Attributes {
		found[a.Name] = true
	}
	for _, want := range []string{"id", "serial", "site", "status", "tags", "custom_fields", "identity_field", "retain_on_delete"} {
		if !found[want] {
			t.Errorf("netbox_dcim_device schema is missing attribute %q", want)
		}
	}
}
