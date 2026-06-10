package provider

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"

	"github.com/saku75/netbox-tf/internal/meta"
	"github.com/saku75/netbox-tf/internal/nbclient"
)

// attrGetter is satisfied by tfsdk.Plan, tfsdk.State and tfsdk.Config.
type attrGetter interface {
	GetAttribute(ctx context.Context, p path.Path, target any) diag.Diagnostics
}

// attrSetter is satisfied by *tfsdk.Plan and *tfsdk.State.
type attrSetter interface {
	SetAttribute(ctx context.Context, p path.Path, val any) diag.Diagnostics
}

// genericResource implements every NetBox object type from catalog metadata.
type genericResource struct {
	res      meta.Resource
	typeName string
	api      *apiData
}

var (
	_ resource.Resource                = (*genericResource)(nil)
	_ resource.ResourceWithConfigure   = (*genericResource)(nil)
	_ resource.ResourceWithImportState = (*genericResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*genericResource)(nil)
)

func newGenericResource(r meta.Resource) func() resource.Resource {
	return func() resource.Resource { return &genericResource{res: r} }
}

func (g *genericResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	g.typeName = req.ProviderTypeName + "_" + g.res.Name
	resp.TypeName = g.typeName
}

func (g *genericResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = resourceSchema(g.res)
}

func (g *genericResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	api, ok := req.ProviderData.(*apiData)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("expected *apiData, got %T", req.ProviderData))
		return
	}
	g.api = api
}

// getValue reads one attribute as its concrete framework value.
func getValue(ctx context.Context, g attrGetter, a meta.Attribute) (attr.Value, diag.Diagnostics) {
	p := path.Root(a.Name)
	switch a.Type {
	case meta.TypeString:
		var v types.String
		d := g.GetAttribute(ctx, p, &v)
		return v, d
	case meta.TypeInt:
		var v types.Int64
		d := g.GetAttribute(ctx, p, &v)
		return v, d
	case meta.TypeFloat:
		var v types.Float64
		d := g.GetAttribute(ctx, p, &v)
		return v, d
	case meta.TypeBool:
		var v types.Bool
		d := g.GetAttribute(ctx, p, &v)
		return v, d
	case meta.TypeListString:
		if a.Kind == meta.KindTags {
			var v types.Set
			d := g.GetAttribute(ctx, p, &v)
			return v, d
		}
		var v types.List
		d := g.GetAttribute(ctx, p, &v)
		return v, d
	case meta.TypeListInt:
		var v types.Set
		d := g.GetAttribute(ctx, p, &v)
		return v, d
	case meta.TypeJSON:
		var v jsontypes.Normalized
		d := g.GetAttribute(ctx, p, &v)
		return v, d
	}
	var v types.String
	d := g.GetAttribute(ctx, p, &v)
	return v, d
}

// buildBody assembles the JSON request body from the planned values. When
// state is non-nil (updates), attributes that are null in the plan but
// non-null in state are sent as explicit JSON nulls to clear them.
func (g *genericResource) buildBody(ctx context.Context, plan attrGetter, state attrGetter) (map[string]any, diag.Diagnostics) {
	var diags diag.Diagnostics
	body := make(map[string]any)

	for _, a := range g.res.Attributes {
		if !a.Writable() {
			continue
		}
		v, d := getValue(ctx, plan, a)
		diags.Append(d...)
		if d.HasError() {
			continue
		}
		if v.IsUnknown() {
			continue
		}
		if v.IsNull() {
			if state == nil {
				continue
			}
			sv, d := getValue(ctx, state, a)
			diags.Append(d...)
			if d.HasError() || sv.IsNull() || sv.IsUnknown() {
				continue
			}
			body[a.Field()] = nil
			continue
		}
		jv, err := valueToJSON(a, v)
		if err != nil {
			diags.AddAttributeError(path.Root(a.Name), "Cannot encode attribute", err.Error())
			continue
		}
		body[a.Field()] = jv
	}
	return body, diags
}

// setStateFromAPI writes the API object into Terraform state. If plan is
// non-nil, configured (known, non-null) writable values from the plan take
// precedence over the server's representation so that the stored state
// matches what Terraform planned; everything else comes from the server.
func (g *genericResource) setStateFromAPI(ctx context.Context, state attrSetter, prior attrGetter, plan attrGetter, obj map[string]any) diag.Diagnostics {
	var diags diag.Diagnostics
	for _, a := range g.res.Attributes {
		p := path.Root(a.Name)

		if a.WriteOnly {
			// Never returned by the API: carry the configured value.
			src := plan
			if src == nil {
				src = prior
			}
			if src != nil {
				v, d := getValue(ctx, src, a)
				diags.Append(d...)
				if !d.HasError() && !v.IsUnknown() {
					diags.Append(state.SetAttribute(ctx, p, v)...)
				}
			}
			continue
		}

		if plan != nil && a.Writable() {
			pv, d := getValue(ctx, plan, a)
			diags.Append(d...)
			if !d.HasError() && !pv.IsUnknown() && !pv.IsNull() {
				diags.Append(state.SetAttribute(ctx, p, pv)...)
				continue
			}
		}

		raw := obj[a.Field()]
		v, err := jsonToValue(a, raw)
		if err != nil {
			diags.AddAttributeError(p, "Cannot decode attribute from NetBox response", err.Error())
			continue
		}
		diags.Append(state.SetAttribute(ctx, p, v)...)
	}
	return diags
}

// copyMetaAttrs persists the engine meta attributes from the plan into state.
func copyMetaAttrs(ctx context.Context, state attrSetter, plan attrGetter) diag.Diagnostics {
	var diags diag.Diagnostics
	var ident types.String
	diags.Append(plan.GetAttribute(ctx, path.Root(attrIdentityField), &ident)...)
	diags.Append(state.SetAttribute(ctx, path.Root(attrIdentityField), ident)...)
	var retain types.Bool
	diags.Append(plan.GetAttribute(ctx, path.Root(attrRetainOnDelete), &retain)...)
	diags.Append(state.SetAttribute(ctx, path.Root(attrRetainOnDelete), retain)...)
	var clear types.Set
	diags.Append(plan.GetAttribute(ctx, path.Root(attrClearFields), &clear)...)
	diags.Append(state.SetAttribute(ctx, path.Root(attrClearFields), clear)...)
	return diags
}

// clearFieldNames reads the clear_fields meta attribute from the given scope.
func clearFieldNames(ctx context.Context, src attrGetter) ([]string, diag.Diagnostics) {
	var diags diag.Diagnostics
	var set types.Set
	diags.Append(src.GetAttribute(ctx, path.Root(attrClearFields), &set)...)
	if diags.HasError() || set.IsNull() || set.IsUnknown() {
		return nil, diags
	}
	var names []string
	for _, el := range set.Elements() {
		if s, ok := el.(types.String); ok && !s.IsNull() && !s.IsUnknown() {
			names = append(names, s.ValueString())
		}
	}
	return names, diags
}

// effectiveIdentityField resolves the identity field for this resource from
// the given scope (plan or state), falling back to provider defaults.
// Returns "" when the numeric ID is the identity.
func (g *genericResource) effectiveIdentityField(ctx context.Context, src attrGetter) (string, diag.Diagnostics) {
	var diags diag.Diagnostics
	var v types.String
	diags.Append(src.GetAttribute(ctx, path.Root(attrIdentityField), &v)...)
	field := ""
	if !v.IsNull() && !v.IsUnknown() {
		field = v.ValueString()
	} else if g.api != nil {
		if def, ok := g.api.identityDefaults[g.typeName]; ok {
			field = def
		} else if def, ok := g.api.identityDefaults[strings.TrimPrefix(g.typeName, "netbox_")]; ok {
			field = def
		}
	}
	if field == "id" {
		field = ""
	}
	return field, diags
}

// validateIdentityField checks that the field is usable as an identity.
func (g *genericResource) validateIdentityField(field string) (meta.Attribute, error) {
	a, ok := g.res.Attr(field)
	if !ok {
		return meta.Attribute{}, fmt.Errorf("resource %s has no attribute %q", g.typeName, field)
	}
	switch a.Kind {
	case meta.KindScalar, meta.KindChoice:
	default:
		return meta.Attribute{}, fmt.Errorf("attribute %q (%s) cannot be used as an identity field; choose a scalar attribute such as serial, name or slug", field, a.Kind)
	}
	if a.WriteOnly {
		return meta.Attribute{}, fmt.Errorf("write-only attribute %q cannot be used as an identity field", field)
	}
	return a, nil
}

// resolveByIdentity looks up the object whose identity attribute equals the
// given value. Returns (nil, nil) when no object matches.
func (g *genericResource) resolveByIdentity(ctx context.Context, a meta.Attribute, value string) (map[string]any, error) {
	results, err := g.api.client.FindByField(ctx, g.res.Path, a.Field(), value)
	if err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return nil, nil
	}
	if len(results) > 1 {
		return nil, fmt.Errorf("identity lookup %s=%q matched more than one object in NetBox; the identity attribute must be unique", a.Field(), value)
	}
	obj := results[0]
	if !rawEqualsFilterValue(a, obj[a.Field()], value) {
		return nil, fmt.Errorf(
			"identity lookup %s=%q returned an object whose %s does not match (got %v). "+
				"The NetBox API probably does not support filtering on this field; choose a different identity_field",
			a.Field(), value, a.Field(), obj[a.Field()])
	}
	return obj, nil
}

func objectID(obj map[string]any) (int64, error) {
	f, ok := obj["id"].(float64)
	if !ok {
		return 0, fmt.Errorf("NetBox response object has no numeric id field")
	}
	return int64(f), nil
}

func (g *genericResource) requireAPI(diags *diag.Diagnostics) bool {
	if g.api == nil || g.api.client == nil {
		diags.AddError("Provider not configured", "The NetBox provider was not configured before use.")
		return false
	}
	return true
}

func (g *genericResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if !g.requireAPI(&resp.Diagnostics) {
		return
	}
	body, diags := g.buildBody(ctx, req.Plan, nil)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	identField, diags := g.effectiveIdentityField(ctx, req.Plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	var obj map[string]any
	var err error
	if identField != "" {
		a, verr := g.validateIdentityField(identField)
		if verr != nil {
			resp.Diagnostics.AddAttributeError(path.Root(attrIdentityField), "Invalid identity_field", verr.Error())
			return
		}
		pv, d := getValue(ctx, req.Plan, a)
		resp.Diagnostics.Append(d...)
		if resp.Diagnostics.HasError() {
			return
		}
		value, serr := stringifyForFilter(a, pv)
		if serr != nil {
			resp.Diagnostics.AddAttributeError(path.Root(a.Name), "Identity attribute has no value",
				fmt.Sprintf("identity_field is %q but %s", identField, serr))
			return
		}

		existing, lerr := g.resolveByIdentity(ctx, a, value)
		if lerr != nil {
			resp.Diagnostics.AddError("NetBox identity lookup failed", lerr.Error())
			return
		}
		if existing != nil {
			id, ierr := objectID(existing)
			if ierr != nil {
				resp.Diagnostics.AddError("NetBox identity lookup failed", ierr.Error())
				return
			}
			tflog.Info(ctx, "adopting existing NetBox object via identity match", map[string]any{
				"type": g.typeName, "field": identField, "value": value, "id": id,
			})
			obj, err = g.api.client.Update(ctx, g.res.Path, id, body)
			if err != nil {
				resp.Diagnostics.AddError("NetBox adopt-update failed", err.Error())
				return
			}
		}
	}

	if obj == nil {
		obj, err = g.api.client.Create(ctx, g.res.Path, body)
		if err != nil {
			resp.Diagnostics.AddError("NetBox create failed", err.Error())
			return
		}
	}

	resp.Diagnostics.Append(g.setStateFromAPI(ctx, &resp.State, nil, req.Plan, obj)...)
	resp.Diagnostics.Append(copyMetaAttrs(ctx, &resp.State, req.Plan)...)
}

func (g *genericResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if !g.requireAPI(&resp.Diagnostics) {
		return
	}

	identField, diags := g.effectiveIdentityField(ctx, req.State)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	var id int64
	resolved := false
	if identField != "" {
		a, verr := g.validateIdentityField(identField)
		if verr != nil {
			resp.Diagnostics.AddAttributeError(path.Root(attrIdentityField), "Invalid identity_field", verr.Error())
			return
		}
		sv, d := getValue(ctx, req.State, a)
		resp.Diagnostics.Append(d...)
		if resp.Diagnostics.HasError() {
			return
		}
		if value, serr := stringifyForFilter(a, sv); serr == nil {
			existing, lerr := g.resolveByIdentity(ctx, a, value)
			if lerr != nil {
				resp.Diagnostics.AddError("NetBox identity lookup failed", lerr.Error())
				return
			}
			if existing == nil {
				resp.State.RemoveResource(ctx)
				return
			}
			oid, ierr := objectID(existing)
			if ierr != nil {
				resp.Diagnostics.AddError("NetBox identity lookup failed", ierr.Error())
				return
			}
			id = oid
			resolved = true
		}
	}

	if !resolved {
		var sid types.Int64
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &sid)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if sid.IsNull() || sid.IsUnknown() {
			resp.State.RemoveResource(ctx)
			return
		}
		id = sid.ValueInt64()
	}

	obj, err := g.api.client.Get(ctx, g.res.Path, id)
	if err != nil {
		if nbclient.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("NetBox read failed", err.Error())
		return
	}

	resp.Diagnostics.Append(g.setStateFromAPI(ctx, &resp.State, req.State, nil, obj)...)
}

func (g *genericResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if !g.requireAPI(&resp.Diagnostics) {
		return
	}
	body, diags := g.buildBody(ctx, req.Plan, req.State)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	var sid types.Int64
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &sid)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if sid.IsNull() || sid.IsUnknown() {
		resp.Diagnostics.AddError("Missing object ID", "Terraform state has no NetBox object ID for this resource; run terraform refresh/plan first.")
		return
	}

	obj, err := g.api.client.Update(ctx, g.res.Path, sid.ValueInt64(), body)
	if err != nil {
		// If the object was replaced out-of-band but the identity still
		// matches another object, re-resolve once and retry.
		identField, d := g.effectiveIdentityField(ctx, req.Plan)
		resp.Diagnostics.Append(d...)
		if nbclient.IsNotFound(err) && identField != "" && !resp.Diagnostics.HasError() {
			if a, verr := g.validateIdentityField(identField); verr == nil {
				if pv, d := getValue(ctx, req.Plan, a); !d.HasError() {
					if value, serr := stringifyForFilter(a, pv); serr == nil {
						if existing, lerr := g.resolveByIdentity(ctx, a, value); lerr == nil && existing != nil {
							if nid, ierr := objectID(existing); ierr == nil {
								obj, err = g.api.client.Update(ctx, g.res.Path, nid, body)
							}
						}
					}
				}
			}
		}
		if err != nil {
			resp.Diagnostics.AddError("NetBox update failed", err.Error())
			return
		}
	}

	resp.Diagnostics.Append(g.setStateFromAPI(ctx, &resp.State, req.State, req.Plan, obj)...)
	resp.Diagnostics.Append(copyMetaAttrs(ctx, &resp.State, req.Plan)...)
}

func (g *genericResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if !g.requireAPI(&resp.Diagnostics) {
		return
	}
	var retain types.Bool
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root(attrRetainOnDelete), &retain)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !retain.IsNull() && retain.ValueBool() {
		tflog.Info(ctx, "retain_on_delete set; leaving NetBox object in place", map[string]any{"type": g.typeName})
		return
	}

	var sid types.Int64
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &sid)...)
	if resp.Diagnostics.HasError() || sid.IsNull() || sid.IsUnknown() {
		return
	}
	if err := g.api.client.Delete(ctx, g.res.Path, sid.ValueInt64()); err != nil && !nbclient.IsNotFound(err) {
		resp.Diagnostics.AddError("NetBox delete failed", err.Error())
	}
}

func (g *genericResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id := strings.TrimSpace(req.ID)

	if n, err := strconv.ParseInt(id, 10, 64); err == nil {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), types.Int64Value(n))...)
		return
	}

	field, value, ok := strings.Cut(id, "=")
	field = strings.TrimSpace(field)
	value = strings.TrimSpace(value)
	if !ok || field == "" || value == "" {
		resp.Diagnostics.AddError("Invalid import ID",
			fmt.Sprintf("Import %s either by numeric ID (e.g. \"123\") or by identity attribute (e.g. \"serial=AB123\" or \"name=core-sw-01\"); got %q.", g.typeName, req.ID))
		return
	}
	a, err := g.validateIdentityField(field)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import identity attribute", err.Error())
		return
	}

	var v attr.Value
	switch a.Type {
	case meta.TypeString:
		v = types.StringValue(value)
	case meta.TypeInt:
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf("attribute %q expects an integer value, got %q", field, value))
			return
		}
		v = types.Int64Value(n)
	case meta.TypeBool:
		b, err := strconv.ParseBool(value)
		if err != nil {
			resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf("attribute %q expects a boolean value, got %q", field, value))
			return
		}
		v = types.BoolValue(b)
	default:
		resp.Diagnostics.AddError("Invalid import identity attribute", fmt.Sprintf("attribute %q (%s) cannot be used for import", field, a.Type))
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(attrIdentityField), types.StringValue(field))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(a.Name), v)...)
}

// ModifyPlan implements identity-driven replacement, explicit attribute
// clearing, and marks computed attributes unknown when an update will occur.
func (g *genericResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return // destroy
	}

	// Plan attributes listed in clear_fields as null; buildBody turns a
	// null plan over non-null state into an explicit JSON null.
	clearNames, diags := clearFieldNames(ctx, req.Plan)
	resp.Diagnostics.Append(diags...)
	for _, name := range clearNames {
		a, ok := g.res.Attr(name)
		if !ok || !a.Writable() {
			resp.Diagnostics.AddAttributeError(path.Root(attrClearFields), "Invalid clear_fields entry",
				fmt.Sprintf("%q is not a writable attribute of %s.", name, g.typeName))
			continue
		}
		if a.Mode == meta.ModeRequired {
			resp.Diagnostics.AddAttributeError(path.Root(attrClearFields), "Invalid clear_fields entry",
				fmt.Sprintf("%q is required and cannot be cleared.", name))
			continue
		}
		cv, d := getValue(ctx, req.Config, a)
		resp.Diagnostics.Append(d...)
		if !d.HasError() && !cv.IsNull() {
			resp.Diagnostics.AddAttributeError(path.Root(attrClearFields), "Conflicting configuration",
				fmt.Sprintf("%q is listed in clear_fields but also set in the configuration; remove one.", name))
			continue
		}
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(a.Name), nullValue(a))...)
	}
	if resp.Diagnostics.HasError() {
		return
	}

	identField, diags := g.effectiveIdentityField(ctx, req.Plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	var identAttr meta.Attribute
	if identField != "" {
		a, err := g.validateIdentityField(identField)
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root(attrIdentityField), "Invalid identity_field", err.Error())
			return
		}
		identAttr = a
		if !a.Filterable {
			resp.Diagnostics.AddAttributeWarning(path.Root(attrIdentityField), "identity_field may not be filterable",
				fmt.Sprintf("The NetBox API schema does not list %q as an exact-match list filter for %s. "+
					"Identity lookups verify the result and will fail cleanly if the server ignores the filter.", identField, g.res.Path))
		}
	}

	if req.State.Raw.IsNull() {
		return // create: nothing further to modify
	}

	// Identity value change forces replacement (a different real-world
	// object is now being addressed).
	if identField != "" {
		pv, d1 := getValue(ctx, req.Plan, identAttr)
		sv, d2 := getValue(ctx, req.State, identAttr)
		resp.Diagnostics.Append(d1...)
		resp.Diagnostics.Append(d2...)
		if !d1.HasError() && !d2.HasError() && !pv.IsUnknown() && !sv.IsNull() && !sv.IsUnknown() && !pv.Equal(sv) {
			resp.RequiresReplace = append(resp.RequiresReplace, path.Root(identAttr.Name))
		}
	}

	// If any writable attribute actually changes, mark pure computed
	// attributes (except the immutable id) unknown so that server-side
	// recalculations cannot conflict with stale planned values.
	changed := false
	for _, a := range g.res.Attributes {
		if !a.Writable() {
			continue
		}
		pv, d1 := getValue(ctx, resp.Plan, a)
		sv, d2 := getValue(ctx, req.State, a)
		if d1.HasError() || d2.HasError() {
			continue
		}
		if pv.IsUnknown() || !pv.Equal(sv) {
			changed = true
			break
		}
	}
	if changed {
		for _, a := range g.res.Attributes {
			if a.Mode != meta.ModeComputed || a.Name == "id" || a.WriteOnly {
				continue
			}
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(a.Name), unknownValue(a))...)
		}
	}
}

func unknownValue(a meta.Attribute) attr.Value {
	switch a.Type {
	case meta.TypeString:
		return types.StringUnknown()
	case meta.TypeInt:
		return types.Int64Unknown()
	case meta.TypeFloat:
		return types.Float64Unknown()
	case meta.TypeBool:
		return types.BoolUnknown()
	case meta.TypeListString:
		if a.Kind == meta.KindTags {
			return types.SetUnknown(types.StringType)
		}
		return types.ListUnknown(types.StringType)
	case meta.TypeListInt:
		return types.SetUnknown(types.Int64Type)
	case meta.TypeJSON:
		return jsontypes.NewNormalizedUnknown()
	}
	return types.StringUnknown()
}
