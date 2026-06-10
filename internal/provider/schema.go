package provider

import (
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	dsschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/saku75/netbox-tf/internal/meta"
)

// Names of engine-level meta attributes added to every managed resource.
const (
	attrIdentityField  = "identity_field"
	attrRetainOnDelete = "retain_on_delete"
	attrClearFields    = "clear_fields"
	attrMatch          = "match"
	attrFilters        = "filters"
	attrExtraQuery     = "extra_query"
	attrLimit          = "limit"
	attrItems          = "items"
)

func attrModes(a meta.Attribute) (required, optional, computed bool) {
	switch a.Mode {
	case meta.ModeRequired:
		return true, false, false
	case meta.ModeOptionalComputed:
		return false, true, true
	default:
		return false, false, true
	}
}

// resourceSchema builds the Terraform schema for a managed resource.
func resourceSchema(r meta.Resource) schema.Schema {
	attrs := make(map[string]schema.Attribute, len(r.Attributes)+2)
	for _, a := range r.Attributes {
		attrs[a.Name] = resourceAttribute(a)
	}

	attrs[attrIdentityField] = schema.StringAttribute{
		Optional: true,
		MarkdownDescription: "Name of the attribute that identifies this object in NetBox instead of its " +
			"numeric ID (for example `serial` or `name`). When set, the provider looks the object up by " +
			"this attribute: on create an existing matching object is adopted and updated in place, on " +
			"read the object is re-resolved by this attribute, and changing the attribute's value forces " +
			"a replacement. The attribute must be unique in NetBox for the objects you manage and must be " +
			"supported as an exact-match list filter by the NetBox API.",
	}
	attrs[attrRetainOnDelete] = schema.BoolAttribute{
		Optional: true,
		MarkdownDescription: "If true, the object is left in place in NetBox when the resource is " +
			"destroyed; Terraform only forgets it. Useful when NetBox objects are also managed by " +
			"other systems and Terraform is only synchronizing properties.",
	}
	attrs[attrClearFields] = schema.SetAttribute{
		ElementType: types.StringType,
		Optional:    true,
		MarkdownDescription: "Attribute names to explicitly clear (set to null) in NetBox on apply, " +
			"e.g. `[\"tenant\"]`. Use this to unset optional attributes that were previously set, " +
			"since omitting an optional attribute keeps its current NetBox value. The listed " +
			"attributes must not be set in the configuration at the same time.",
	}

	return schema.Schema{
		MarkdownDescription: r.Description,
		Attributes:          attrs,
	}
}

func resourceAttribute(a meta.Attribute) schema.Attribute {
	required, optional, computed := attrModes(a)
	desc := attributeDescription(a)

	switch a.Type {
	case meta.TypeString:
		var validators []validator.String
		if len(a.Choices) > 0 && a.Mode != meta.ModeComputed {
			validators = append(validators, stringvalidator.OneOf(a.Choices...))
		}
		return schema.StringAttribute{
			Required: required, Optional: optional, Computed: computed,
			Sensitive: a.Sensitive, Validators: validators, MarkdownDescription: desc,
		}
	case meta.TypeInt:
		var modifiers []planmodifier.Int64
		if a.Name == "id" {
			modifiers = append(modifiers, int64planmodifier.UseStateForUnknown())
		}
		return schema.Int64Attribute{
			Required: required, Optional: optional, Computed: computed,
			Sensitive: a.Sensitive, PlanModifiers: modifiers, MarkdownDescription: desc,
		}
	case meta.TypeFloat:
		return schema.Float64Attribute{
			Required: required, Optional: optional, Computed: computed, MarkdownDescription: desc,
		}
	case meta.TypeBool:
		return schema.BoolAttribute{
			Required: required, Optional: optional, Computed: computed, MarkdownDescription: desc,
		}
	case meta.TypeListString:
		if a.Kind == meta.KindTags {
			return schema.SetAttribute{
				ElementType: types.StringType,
				Required:    required, Optional: optional, Computed: computed, MarkdownDescription: desc,
			}
		}
		return schema.ListAttribute{
			ElementType: types.StringType,
			Required:    required, Optional: optional, Computed: computed, MarkdownDescription: desc,
		}
	case meta.TypeListInt:
		return schema.SetAttribute{
			ElementType: types.Int64Type,
			Required:    required, Optional: optional, Computed: computed, MarkdownDescription: desc,
		}
	case meta.TypeJSON:
		return schema.StringAttribute{
			CustomType: jsontypes.NormalizedType{},
			Required:   required, Optional: optional, Computed: computed,
			Sensitive: a.Sensitive, MarkdownDescription: desc,
		}
	default:
		return schema.StringAttribute{
			Required: required, Optional: optional, Computed: computed, MarkdownDescription: desc,
		}
	}
}

func attributeDescription(a meta.Attribute) string {
	desc := a.Description
	switch a.Kind {
	case meta.KindRelation:
		desc = joinDesc(desc, "Numeric ID of the related "+a.Field()+" object.")
	case meta.KindRelationList:
		desc = joinDesc(desc, "Set of numeric IDs of related objects.")
	case meta.KindTags:
		desc = joinDesc(desc, "Set of tag names. The tags must already exist in NetBox.")
	case meta.KindJSON:
		desc = joinDesc(desc, "JSON-encoded value; use `jsonencode(...)`.")
	}
	if a.WriteOnly {
		desc = joinDesc(desc, "Write-only: NetBox never returns this value, so it is stored in state as configured.")
	}
	return desc
}

func joinDesc(a, b string) string {
	if a == "" {
		return b
	}
	return a + " " + b
}

// itemObjectType is the object type of one element of a list data source's
// `items` attribute.
func itemObjectType(r meta.Resource) types.ObjectType {
	attrTypes := make(map[string]attr.Type, len(r.Attributes))
	for _, a := range r.Attributes {
		attrTypes[a.Name] = attrType(a)
	}
	return types.ObjectType{AttrTypes: attrTypes}
}

// dataSourceSchema builds the schema for the single-object data source. All
// API attributes are computed; filterable ones are also optional so they can
// be used directly as lookup filters.
func dataSourceSchema(r meta.Resource) dsschema.Schema {
	attrs := make(map[string]dsschema.Attribute, len(r.Attributes)+1)
	for _, a := range r.Attributes {
		if a.WriteOnly {
			continue
		}
		optional := a.Filterable || a.Name == "id"
		attrs[a.Name] = dataSourceAttribute(a, optional)
	}
	attrs[attrMatch] = dsschema.MapAttribute{
		ElementType: types.StringType,
		Optional:    true,
		MarkdownDescription: "Additional NetBox list filter parameters used to locate the object, " +
			"for example `{ site_id = \"3\", \"cf_owner\" = \"team-a\" }`. Combined with any " +
			"filterable attributes set on this data source; the query must match exactly one object.",
	}

	return dsschema.Schema{
		MarkdownDescription: r.Description,
		Attributes:          attrs,
	}
}

func dataSourceAttribute(a meta.Attribute, optional bool) dsschema.Attribute {
	desc := attributeDescription(a)
	switch a.Type {
	case meta.TypeString:
		return dsschema.StringAttribute{Optional: optional, Computed: true, Sensitive: a.Sensitive, MarkdownDescription: desc}
	case meta.TypeInt:
		return dsschema.Int64Attribute{Optional: optional, Computed: true, MarkdownDescription: desc}
	case meta.TypeFloat:
		return dsschema.Float64Attribute{Optional: optional, Computed: true, MarkdownDescription: desc}
	case meta.TypeBool:
		return dsschema.BoolAttribute{Optional: optional, Computed: true, MarkdownDescription: desc}
	case meta.TypeListString:
		if a.Kind == meta.KindTags {
			return dsschema.SetAttribute{ElementType: types.StringType, Computed: true, MarkdownDescription: desc}
		}
		return dsschema.ListAttribute{ElementType: types.StringType, Computed: true, MarkdownDescription: desc}
	case meta.TypeListInt:
		return dsschema.SetAttribute{ElementType: types.Int64Type, Computed: true, MarkdownDescription: desc}
	case meta.TypeJSON:
		return dsschema.StringAttribute{CustomType: jsontypes.NormalizedType{}, Computed: true, Sensitive: a.Sensitive, MarkdownDescription: desc}
	default:
		return dsschema.StringAttribute{Computed: true, MarkdownDescription: desc}
	}
}

// listDataSourceSchema builds the schema for the plural list data source.
func listDataSourceSchema(r meta.Resource) dsschema.Schema {
	itemType := itemObjectType(r)
	return dsschema.Schema{
		MarkdownDescription: fmt.Sprintf("Lists NetBox %s objects matching the given filters.", r.Name),
		Attributes: map[string]dsschema.Attribute{
			attrFilters: dsschema.MapAttribute{
				ElementType: types.StringType,
				Optional:    true,
				MarkdownDescription: "NetBox list filter parameters, e.g. `{ status = \"active\", site_id = \"3\" }`. " +
					"See the NetBox API documentation for the filters supported by this endpoint.",
			},
			attrExtraQuery: dsschema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Raw query string appended to the list request, for repeated or " +
					"advanced parameters, e.g. `\"site_id=1&site_id=2\"`.",
			},
			attrLimit: dsschema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "Maximum number of objects to return. 0 or unset returns all matches.",
			},
			attrItems: dsschema.ListAttribute{
				ElementType:         itemType,
				Computed:            true,
				MarkdownDescription: "Matching objects.",
			},
		},
	}
}
