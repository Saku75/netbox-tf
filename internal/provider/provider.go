// Package provider implements a metadata-driven Terraform provider covering
// the entire NetBox REST API. Resources and data sources are instantiated
// from a catalog generated out of the NetBox OpenAPI schema (see
// tools/generate), so provider coverage tracks the NetBox version the
// catalog was generated from.
package provider

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"

	"github.com/saku75/netbox-tf/internal/meta"
	"github.com/saku75/netbox-tf/internal/nbclient"
)

//go:embed catalog.json
var catalogJSON []byte

var catalog = func() *meta.Catalog {
	c, err := meta.Load(catalogJSON)
	if err != nil {
		panic(fmt.Sprintf("embedded catalog is invalid: %v", err))
	}
	return c
}()

// Catalog exposes the embedded catalog (used by docs generation and tests).
func Catalog() *meta.Catalog { return catalog }

// apiData is shared with every resource and data source via Configure.
type apiData struct {
	client           *nbclient.Client
	identityDefaults map[string]string
}

type netboxProvider struct {
	version string
}

type netboxProviderModel struct {
	ServerURL             types.String `tfsdk:"server_url"`
	APIToken              types.String `tfsdk:"api_token"`
	InsecureSkipVerify    types.Bool   `tfsdk:"insecure_skip_verify"`
	CACertPEM             types.String `tfsdk:"ca_cert_pem"`
	RequestTimeoutSeconds types.Int64  `tfsdk:"request_timeout_seconds"`
	MaxRetries            types.Int64  `tfsdk:"max_retries"`
	Headers               types.Map    `tfsdk:"headers"`
	DefaultIdentityFields types.Map    `tfsdk:"default_identity_fields"`
	SkipVersionCheck      types.Bool   `tfsdk:"skip_version_check"`
}

var _ provider.Provider = (*netboxProvider)(nil)

// New returns the provider factory.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &netboxProvider{version: version}
	}
}

func (p *netboxProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "netbox"
	resp.Version = p.version
}

func (p *netboxProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: fmt.Sprintf(
			"Manage NetBox objects via the NetBox REST API. This provider is generated from the NetBox "+
				"OpenAPI schema (currently NetBox %s) and exposes every NetBox object type as a resource "+
				"(`netbox_<app>_<type>`) plus single (`netbox_<app>_<type>`) and list "+
				"(`netbox_<app>_<type>_list`) data sources.", catalog.NetBoxVersion),
		Attributes: map[string]schema.Attribute{
			"server_url": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "URL of the NetBox installation, e.g. `https://netbox.example.com` " +
					"(subpaths are supported). Falls back to the `NETBOX_SERVER_URL` or `NETBOX_URL` " +
					"environment variable.",
			},
			"api_token": schema.StringAttribute{
				Optional:  true,
				Sensitive: true,
				MarkdownDescription: "NetBox API token. Falls back to the `NETBOX_API_TOKEN` or " +
					"`NETBOX_TOKEN` environment variable.",
			},
			"insecure_skip_verify": schema.BoolAttribute{
				Optional:            true,
				MarkdownDescription: "Skip TLS certificate verification. Defaults to false.",
			},
			"ca_cert_pem": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Additional trusted CA certificates in PEM format.",
			},
			"request_timeout_seconds": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "Per-request timeout in seconds. Defaults to 30.",
			},
			"max_retries": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "Retries for HTTP 429/502/503/504 and transport errors. Defaults to 3.",
			},
			"headers": schema.MapAttribute{
				ElementType:         types.StringType,
				Optional:            true,
				MarkdownDescription: "Extra HTTP headers sent with every request.",
			},
			"default_identity_fields": schema.MapAttribute{
				ElementType: types.StringType,
				Optional:    true,
				MarkdownDescription: "Default `identity_field` per resource type, e.g. " +
					"`{ netbox_dcim_device = \"serial\" }`. Individual resources can still override " +
					"this with their own `identity_field`.",
			},
			"skip_version_check": schema.BoolAttribute{
				Optional: true,
				MarkdownDescription: "Skip the connectivity/version check against `/api/status/` " +
					"during provider configuration.",
			},
		},
	}
}

func (p *netboxProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg netboxProviderModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	serverURL := stringOr(cfg.ServerURL, os.Getenv("NETBOX_SERVER_URL"), os.Getenv("NETBOX_URL"))
	if serverURL == "" {
		resp.Diagnostics.AddError("Missing NetBox server URL",
			"Set `server_url` in the provider configuration or the NETBOX_SERVER_URL (or NETBOX_URL) environment variable.")
		return
	}
	token := stringOr(cfg.APIToken, os.Getenv("NETBOX_API_TOKEN"), os.Getenv("NETBOX_TOKEN"))
	if token == "" {
		resp.Diagnostics.AddWarning("No NetBox API token configured",
			"Set `api_token` or the NETBOX_API_TOKEN (or NETBOX_TOKEN) environment variable; "+
				"most NetBox installations reject anonymous API access.")
	}

	clientCfg := nbclient.Config{
		ServerURL: serverURL,
		APIToken:  token,
		UserAgent: "terraform-provider-netbox/" + p.version,
	}
	if !cfg.InsecureSkipVerify.IsNull() {
		clientCfg.InsecureSkipVerify = cfg.InsecureSkipVerify.ValueBool()
	} else if v := os.Getenv("NETBOX_INSECURE_SKIP_VERIFY"); v != "" {
		b, _ := strconv.ParseBool(v)
		clientCfg.InsecureSkipVerify = b
	}
	if !cfg.CACertPEM.IsNull() {
		clientCfg.CACertPEM = cfg.CACertPEM.ValueString()
	}
	if !cfg.RequestTimeoutSeconds.IsNull() {
		clientCfg.RequestTimeout = time.Duration(cfg.RequestTimeoutSeconds.ValueInt64()) * time.Second
	}
	clientCfg.MaxRetries = 3
	if !cfg.MaxRetries.IsNull() {
		clientCfg.MaxRetries = int(cfg.MaxRetries.ValueInt64())
	}
	if !cfg.Headers.IsNull() && !cfg.Headers.IsUnknown() {
		clientCfg.Headers = map[string]string{}
		for k, v := range cfg.Headers.Elements() {
			if s, ok := v.(types.String); ok && !s.IsNull() {
				clientCfg.Headers[k] = s.ValueString()
			}
		}
	}

	client, err := nbclient.New(clientCfg)
	if err != nil {
		resp.Diagnostics.AddError("Invalid NetBox provider configuration", err.Error())
		return
	}

	identityDefaults := map[string]string{}
	if !cfg.DefaultIdentityFields.IsNull() && !cfg.DefaultIdentityFields.IsUnknown() {
		for k, v := range cfg.DefaultIdentityFields.Elements() {
			s, ok := v.(types.String)
			if !ok || s.IsNull() || s.IsUnknown() {
				continue
			}
			identityDefaults[k] = s.ValueString()
		}
	}

	if cfg.SkipVersionCheck.IsNull() || !cfg.SkipVersionCheck.ValueBool() {
		statusCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		status, err := client.Status(statusCtx)
		if err != nil {
			resp.Diagnostics.AddError("Cannot reach NetBox",
				fmt.Sprintf("GET /api/status/ failed: %s. Set skip_version_check = true to bypass this check.", err))
			return
		}
		serverVersion, _ := status["netbox-version"].(string)
		tflog.Info(ctx, "connected to NetBox", map[string]any{
			"server_version":  serverVersion,
			"catalog_version": catalog.NetBoxVersion,
		})
		if serverVersion != "" && serverVersion != catalog.NetBoxVersion {
			resp.Diagnostics.AddWarning("NetBox version differs from provider catalog",
				fmt.Sprintf("The server runs NetBox %s but this provider was generated from the NetBox %s API schema. "+
					"Most operations work across nearby versions; regenerate the provider catalog for exact parity.",
					serverVersion, catalog.NetBoxVersion))
		}
	}

	data := &apiData{client: client, identityDefaults: identityDefaults}
	resp.ResourceData = data
	resp.DataSourceData = data
}

func (p *netboxProvider) Resources(_ context.Context) []func() resource.Resource {
	out := make([]func() resource.Resource, 0, len(catalog.Resources))
	for _, r := range catalog.Resources {
		if r.IsResource() {
			out = append(out, newGenericResource(r))
		}
	}
	return out
}

func (p *netboxProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	out := make([]func() datasource.DataSource, 0, 2*len(catalog.Resources))
	for _, r := range catalog.Resources {
		out = append(out, newGenericDataSource(r))
		out = append(out, newGenericListDataSource(r))
	}
	return out
}

func stringOr(v types.String, fallbacks ...string) string {
	if !v.IsNull() && !v.IsUnknown() && v.ValueString() != "" {
		return v.ValueString()
	}
	for _, f := range fallbacks {
		if f != "" {
			return f
		}
	}
	return ""
}
