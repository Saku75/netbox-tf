// terraform-provider-netbox is a Terraform provider for NetBox generated
// from the NetBox OpenAPI schema.
package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/saku75/netbox-tf/internal/provider"
)

// Set via -ldflags "-X main.version=..." at release time.
var version = "dev"

func main() {
	var debug bool
	flag.BoolVar(&debug, "debug", false, "run with support for debuggers like delve")
	flag.Parse()

	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: "registry.terraform.io/saku75/netbox",
		Debug:   debug,
	})
	if err != nil {
		log.Fatal(err)
	}
}
