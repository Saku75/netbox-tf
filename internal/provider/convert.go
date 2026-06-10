package provider

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/saku75/netbox-tf/internal/meta"
)

// attrType returns the Terraform value type for a catalog attribute.
func attrType(a meta.Attribute) attr.Type {
	switch a.Type {
	case meta.TypeString:
		return types.StringType
	case meta.TypeInt:
		return types.Int64Type
	case meta.TypeFloat:
		return types.Float64Type
	case meta.TypeBool:
		return types.BoolType
	case meta.TypeListString:
		if a.Kind == meta.KindTags {
			return types.SetType{ElemType: types.StringType}
		}
		return types.ListType{ElemType: types.StringType}
	case meta.TypeListInt:
		return types.SetType{ElemType: types.Int64Type}
	case meta.TypeJSON:
		return jsontypes.NormalizedType{}
	default:
		return types.StringType
	}
}

// nullValue returns the null value of the attribute's type.
func nullValue(a meta.Attribute) attr.Value {
	switch a.Type {
	case meta.TypeString:
		return types.StringNull()
	case meta.TypeInt:
		return types.Int64Null()
	case meta.TypeFloat:
		return types.Float64Null()
	case meta.TypeBool:
		return types.BoolNull()
	case meta.TypeListString:
		if a.Kind == meta.KindTags {
			return types.SetNull(types.StringType)
		}
		return types.ListNull(types.StringType)
	case meta.TypeListInt:
		return types.SetNull(types.Int64Type)
	case meta.TypeJSON:
		return jsontypes.NewNormalizedNull()
	default:
		return types.StringNull()
	}
}

// jsonToValue converts a raw JSON value from a NetBox API response into the
// Terraform value for the attribute, applying the attribute kind's
// flattening rules (relations -> IDs, choices -> values, tags -> names).
func jsonToValue(a meta.Attribute, raw any) (attr.Value, error) {
	if raw == nil {
		return nullValue(a), nil
	}

	switch a.Kind {
	case meta.KindRelation:
		switch v := raw.(type) {
		case map[string]any:
			id, ok := v["id"]
			if !ok {
				return nullValue(a), fmt.Errorf("attribute %q: related object has no id", a.Name)
			}
			return jsonScalar(a, id)
		default:
			return jsonScalar(a, raw)
		}

	case meta.KindChoice:
		if m, ok := raw.(map[string]any); ok {
			return jsonScalar(a, m["value"])
		}
		return jsonScalar(a, raw)

	case meta.KindTags:
		list, ok := raw.([]any)
		if !ok {
			return nullValue(a), fmt.Errorf("attribute %q: expected tag list, got %T", a.Name, raw)
		}
		names := make([]attr.Value, 0, len(list))
		for _, item := range list {
			switch t := item.(type) {
			case map[string]any:
				name, _ := t["name"].(string)
				names = append(names, types.StringValue(name))
			case string:
				names = append(names, types.StringValue(t))
			default:
				return nullValue(a), fmt.Errorf("attribute %q: unexpected tag entry %T", a.Name, item)
			}
		}
		v, diags := types.SetValue(types.StringType, names)
		if diags.HasError() {
			return nullValue(a), fmt.Errorf("attribute %q: building tag set", a.Name)
		}
		return v, nil

	case meta.KindRelationList:
		list, ok := raw.([]any)
		if !ok {
			return nullValue(a), fmt.Errorf("attribute %q: expected list, got %T", a.Name, raw)
		}
		ids := make([]attr.Value, 0, len(list))
		for _, item := range list {
			switch t := item.(type) {
			case map[string]any:
				f, ok := t["id"].(float64)
				if !ok {
					return nullValue(a), fmt.Errorf("attribute %q: related object has no numeric id", a.Name)
				}
				ids = append(ids, types.Int64Value(int64(f)))
			case float64:
				ids = append(ids, types.Int64Value(int64(t)))
			default:
				return nullValue(a), fmt.Errorf("attribute %q: unexpected list entry %T", a.Name, item)
			}
		}
		v, diags := types.SetValue(types.Int64Type, ids)
		if diags.HasError() {
			return nullValue(a), fmt.Errorf("attribute %q: building id set", a.Name)
		}
		return v, nil

	case meta.KindJSON:
		encoded, err := json.Marshal(raw)
		if err != nil {
			return nullValue(a), fmt.Errorf("attribute %q: encoding JSON: %w", a.Name, err)
		}
		return jsontypes.NewNormalizedValue(string(encoded)), nil

	default: // KindScalar
		if a.Type == meta.TypeListString {
			list, ok := raw.([]any)
			if !ok {
				return nullValue(a), fmt.Errorf("attribute %q: expected string list, got %T", a.Name, raw)
			}
			vals := make([]attr.Value, 0, len(list))
			for _, item := range list {
				s, ok := item.(string)
				if !ok {
					return nullValue(a), fmt.Errorf("attribute %q: unexpected list entry %T", a.Name, item)
				}
				vals = append(vals, types.StringValue(s))
			}
			v, diags := types.ListValue(types.StringType, vals)
			if diags.HasError() {
				return nullValue(a), fmt.Errorf("attribute %q: building string list", a.Name)
			}
			return v, nil
		}
		return jsonScalar(a, raw)
	}
}

func jsonScalar(a meta.Attribute, raw any) (attr.Value, error) {
	if raw == nil {
		return nullValue(a), nil
	}
	switch a.Type {
	case meta.TypeString:
		switch v := raw.(type) {
		case string:
			return types.StringValue(v), nil
		case float64:
			// Some choice values are numeric on the wire.
			return types.StringValue(trimFloat(v)), nil
		case bool:
			return types.StringValue(fmt.Sprintf("%t", v)), nil
		}
	case meta.TypeInt:
		if v, ok := raw.(float64); ok {
			return types.Int64Value(int64(v)), nil
		}
	case meta.TypeFloat:
		if v, ok := raw.(float64); ok {
			return types.Float64Value(v), nil
		}
	case meta.TypeBool:
		if v, ok := raw.(bool); ok {
			return types.BoolValue(v), nil
		}
	}
	return nullValue(a), fmt.Errorf("attribute %q: cannot convert %T to %s", a.Name, raw, a.Type)
}

func trimFloat(v float64) string {
	if v == math.Trunc(v) {
		return fmt.Sprintf("%d", int64(v))
	}
	return fmt.Sprintf("%g", v)
}

// valueToJSON converts a known, non-null Terraform value into the JSON value
// sent to the NetBox API for the attribute.
func valueToJSON(a meta.Attribute, v attr.Value) (any, error) {
	switch a.Kind {
	case meta.KindTags:
		set, ok := v.(types.Set)
		if !ok {
			return nil, fmt.Errorf("attribute %q: expected set value", a.Name)
		}
		names := make([]string, 0, len(set.Elements()))
		for _, el := range set.Elements() {
			s, ok := el.(types.String)
			if !ok || s.IsNull() || s.IsUnknown() {
				continue
			}
			names = append(names, s.ValueString())
		}
		sort.Strings(names)
		tags := make([]map[string]any, 0, len(names))
		for _, n := range names {
			tags = append(tags, map[string]any{"name": n})
		}
		return tags, nil

	case meta.KindRelationList:
		set, ok := v.(types.Set)
		if !ok {
			return nil, fmt.Errorf("attribute %q: expected set value", a.Name)
		}
		ids := make([]int64, 0, len(set.Elements()))
		for _, el := range set.Elements() {
			i, ok := el.(types.Int64)
			if !ok || i.IsNull() || i.IsUnknown() {
				continue
			}
			ids = append(ids, i.ValueInt64())
		}
		sort.Slice(ids, func(x, y int) bool { return ids[x] < ids[y] })
		return ids, nil

	case meta.KindJSON:
		s, ok := v.(jsontypes.Normalized)
		if !ok {
			if sv, okStr := v.(types.String); okStr {
				return json.RawMessage(sv.ValueString()), nil
			}
			return nil, fmt.Errorf("attribute %q: expected JSON string value", a.Name)
		}
		return json.RawMessage(s.ValueString()), nil

	default:
		switch a.Type {
		case meta.TypeString:
			return v.(types.String).ValueString(), nil
		case meta.TypeInt:
			return v.(types.Int64).ValueInt64(), nil
		case meta.TypeFloat:
			return v.(types.Float64).ValueFloat64(), nil
		case meta.TypeBool:
			return v.(types.Bool).ValueBool(), nil
		case meta.TypeListString:
			list, ok := v.(types.List)
			if !ok {
				return nil, fmt.Errorf("attribute %q: expected list value", a.Name)
			}
			out := make([]string, 0, len(list.Elements()))
			for _, el := range list.Elements() {
				s, ok := el.(types.String)
				if !ok || s.IsNull() || s.IsUnknown() {
					continue
				}
				out = append(out, s.ValueString())
			}
			return out, nil
		}
	}
	return nil, fmt.Errorf("attribute %q: unsupported type %s", a.Name, a.Type)
}

// stringifyForFilter renders a Terraform value as the string used in a NetBox
// list filter query parameter (for identity lookups).
func stringifyForFilter(a meta.Attribute, v attr.Value) (string, error) {
	if v.IsNull() || v.IsUnknown() {
		return "", fmt.Errorf("attribute %q has no value", a.Name)
	}
	switch a.Type {
	case meta.TypeString:
		return v.(types.String).ValueString(), nil
	case meta.TypeInt:
		return fmt.Sprintf("%d", v.(types.Int64).ValueInt64()), nil
	case meta.TypeFloat:
		return fmt.Sprintf("%g", v.(types.Float64).ValueFloat64()), nil
	case meta.TypeBool:
		return fmt.Sprintf("%t", v.(types.Bool).ValueBool()), nil
	}
	return "", fmt.Errorf("attribute %q (%s) cannot be used as an identity field", a.Name, a.Type)
}

// rawEqualsFilterValue compares an API response field against the filter
// string used to look it up, to detect filters the server silently ignored.
func rawEqualsFilterValue(a meta.Attribute, raw any, filterValue string) bool {
	if raw == nil {
		return false
	}
	switch v := raw.(type) {
	case string:
		return v == filterValue
	case float64:
		return trimFloat(v) == filterValue
	case bool:
		return fmt.Sprintf("%t", v) == filterValue
	case map[string]any:
		// Choice fields: compare the inner value.
		if inner, ok := v["value"]; ok {
			return rawEqualsFilterValue(a, inner, filterValue)
		}
		if id, ok := v["id"]; ok {
			return rawEqualsFilterValue(a, id, filterValue)
		}
	}
	return false
}
