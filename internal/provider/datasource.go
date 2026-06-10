package provider

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/saku75/netbox-tf/internal/meta"
)

// genericDataSource looks up exactly one object of a NetBox type.
type genericDataSource struct {
	res      meta.Resource
	typeName string
	api      *apiData
}

var (
	_ datasource.DataSource              = (*genericDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*genericDataSource)(nil)
)

func newGenericDataSource(r meta.Resource) func() datasource.DataSource {
	return func() datasource.DataSource { return &genericDataSource{res: r} }
}

func (d *genericDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	d.typeName = req.ProviderTypeName + "_" + d.res.Name
	resp.TypeName = d.typeName
}

func (d *genericDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = dataSourceSchema(d.res)
}

func (d *genericDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	api, ok := req.ProviderData.(*apiData)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("expected *apiData, got %T", req.ProviderData))
		return
	}
	d.api = api
}

func (d *genericDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.api == nil || d.api.client == nil {
		resp.Diagnostics.AddError("Provider not configured", "The NetBox provider was not configured before use.")
		return
	}

	// Direct lookup by ID when configured.
	var idVal types.Int64
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("id"), &idVal)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var obj map[string]any
	if !idVal.IsNull() && !idVal.IsUnknown() {
		var err error
		obj, err = d.api.client.Get(ctx, d.res.Path, idVal.ValueInt64())
		if err != nil {
			resp.Diagnostics.AddError("NetBox lookup failed", err.Error())
			return
		}
	} else {
		query := url.Values{}

		// Filterable attributes configured directly on the data source.
		for _, a := range d.res.Attributes {
			if a.Name == "id" || !a.Filterable || a.WriteOnly {
				continue
			}
			switch a.Kind {
			case meta.KindScalar, meta.KindChoice:
			default:
				continue
			}
			v, diags := getValue(ctx, req.Config, a)
			resp.Diagnostics.Append(diags...)
			if diags.HasError() || v.IsNull() || v.IsUnknown() {
				continue
			}
			s, err := stringifyForFilter(a, v)
			if err != nil {
				continue
			}
			query.Set(a.Field(), s)
		}

		// Arbitrary extra filters.
		var match types.Map
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(attrMatch), &match)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if !match.IsNull() && !match.IsUnknown() {
			for k, v := range match.Elements() {
				s, ok := v.(types.String)
				if !ok || s.IsNull() || s.IsUnknown() {
					continue
				}
				query.Set(k, s.ValueString())
			}
		}

		if len(query) == 0 {
			resp.Diagnostics.AddError("Missing lookup criteria",
				fmt.Sprintf("Set `id`, one or more filterable attributes, or `match` filters to look up a %s.", d.typeName))
			return
		}
		query.Set("limit", "2")
		page, err := d.api.client.List(ctx, d.res.Path, query)
		if err != nil {
			resp.Diagnostics.AddError("NetBox lookup failed", err.Error())
			return
		}
		switch len(page.Results) {
		case 0:
			resp.Diagnostics.AddError("No match", fmt.Sprintf("No %s matches %s.", d.typeName, queryString(query)))
			return
		case 1:
			// Fetch the detail representation for completeness.
			id, err := objectID(page.Results[0])
			if err != nil {
				resp.Diagnostics.AddError("NetBox lookup failed", err.Error())
				return
			}
			obj, err = d.api.client.Get(ctx, d.res.Path, id)
			if err != nil {
				resp.Diagnostics.AddError("NetBox lookup failed", err.Error())
				return
			}
		default:
			resp.Diagnostics.AddError("Ambiguous match",
				fmt.Sprintf("More than one %s matches %s (%d total); add filters until exactly one matches.",
					d.typeName, queryString(query), page.Count))
			return
		}
	}

	for _, a := range d.res.Attributes {
		if a.WriteOnly {
			continue
		}
		v, err := jsonToValue(a, obj[a.Field()])
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root(a.Name), "Cannot decode attribute", err.Error())
			continue
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(a.Name), v)...)
	}
}

func queryString(q url.Values) string {
	parts := make([]string, 0, len(q))
	for k, vs := range q {
		if k == "limit" {
			continue
		}
		for _, v := range vs {
			parts = append(parts, k+"="+v)
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "&")
}

// genericListDataSource lists objects of a NetBox type.
type genericListDataSource struct {
	res      meta.Resource
	typeName string
	api      *apiData
}

var (
	_ datasource.DataSource              = (*genericListDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*genericListDataSource)(nil)
)

func newGenericListDataSource(r meta.Resource) func() datasource.DataSource {
	return func() datasource.DataSource { return &genericListDataSource{res: r} }
}

func (d *genericListDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	d.typeName = req.ProviderTypeName + "_" + d.res.Name + "_list"
	resp.TypeName = d.typeName
}

func (d *genericListDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = listDataSourceSchema(d.res)
}

func (d *genericListDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	api, ok := req.ProviderData.(*apiData)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("expected *apiData, got %T", req.ProviderData))
		return
	}
	d.api = api
}

func (d *genericListDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.api == nil || d.api.client == nil {
		resp.Diagnostics.AddError("Provider not configured", "The NetBox provider was not configured before use.")
		return
	}

	query := url.Values{}

	var filters types.Map
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(attrFilters), &filters)...)
	if !filters.IsNull() && !filters.IsUnknown() {
		for k, v := range filters.Elements() {
			s, ok := v.(types.String)
			if !ok || s.IsNull() || s.IsUnknown() {
				continue
			}
			query.Set(k, s.ValueString())
		}
	}

	var extra types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(attrExtraQuery), &extra)...)
	if !extra.IsNull() && !extra.IsUnknown() && extra.ValueString() != "" {
		parsed, err := url.ParseQuery(extra.ValueString())
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root(attrExtraQuery), "Invalid query string", err.Error())
			return
		}
		for k, vs := range parsed {
			for _, v := range vs {
				query.Add(k, v)
			}
		}
	}

	var limit types.Int64
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(attrLimit), &limit)...)
	max := int64(0)
	if !limit.IsNull() && !limit.IsUnknown() {
		max = limit.ValueInt64()
	}
	if resp.Diagnostics.HasError() {
		return
	}

	results, err := d.api.client.ListAll(ctx, d.res.Path, query, max)
	if err != nil {
		resp.Diagnostics.AddError("NetBox list failed", err.Error())
		return
	}

	itemType := itemObjectType(d.res)
	items := make([]attr.Value, 0, len(results))
	for _, obj := range results {
		item, diags := d.objectValue(itemType, obj)
		resp.Diagnostics.Append(diags...)
		if diags.HasError() {
			return
		}
		items = append(items, item)
	}

	listVal, diags := types.ListValue(itemType, items)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(attrItems), listVal)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(attrFilters), filters)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(attrExtraQuery), extra)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(attrLimit), limit)...)
}

func (d *genericListDataSource) objectValue(itemType types.ObjectType, obj map[string]any) (attr.Value, diag.Diagnostics) {
	var diags diag.Diagnostics
	values := make(map[string]attr.Value, len(d.res.Attributes))
	for _, a := range d.res.Attributes {
		if a.WriteOnly {
			values[a.Name] = nullValue(a)
			continue
		}
		v, err := jsonToValue(a, obj[a.Field()])
		if err != nil {
			diags.AddError("Cannot decode attribute", fmt.Sprintf("%s: %s", d.typeName, err))
			return nil, diags
		}
		values[a.Name] = v
	}
	objVal, d2 := types.ObjectValue(itemType.AttrTypes, values)
	diags.Append(d2...)
	return objVal, diags
}
