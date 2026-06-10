package provider

import (
	"encoding/json"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/saku75/netbox-tf/internal/meta"
)

func mustJSON(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestJSONToValue(t *testing.T) {
	cases := []struct {
		name string
		attr meta.Attribute
		raw  any
		want attr.Value
	}{
		{
			name: "relation object to id",
			attr: meta.Attribute{Name: "site", Type: meta.TypeInt, Kind: meta.KindRelation},
			raw:  mustJSON(t, `{"id": 42, "name": "HQ", "slug": "hq"}`),
			want: types.Int64Value(42),
		},
		{
			name: "relation null",
			attr: meta.Attribute{Name: "tenant", Type: meta.TypeInt, Kind: meta.KindRelation},
			raw:  nil,
			want: types.Int64Null(),
		},
		{
			name: "choice object to value",
			attr: meta.Attribute{Name: "status", Type: meta.TypeString, Kind: meta.KindChoice},
			raw:  mustJSON(t, `{"value": "active", "label": "Active"}`),
			want: types.StringValue("active"),
		},
		{
			name: "numeric choice object",
			attr: meta.Attribute{Name: "family", Type: meta.TypeInt, Kind: meta.KindChoice},
			raw:  mustJSON(t, `{"value": 4, "label": "IPv4"}`),
			want: types.Int64Value(4),
		},
		{
			name: "plain string choice",
			attr: meta.Attribute{Name: "status", Type: meta.TypeString, Kind: meta.KindChoice},
			raw:  "active",
			want: types.StringValue("active"),
		},
		{
			name: "tags to names",
			attr: meta.Attribute{Name: "tags", Type: meta.TypeListString, Kind: meta.KindTags},
			raw:  mustJSON(t, `[{"id":1,"name":"prod","slug":"prod"},{"id":2,"name":"web","slug":"web"}]`),
			want: types.SetValueMust(types.StringType, []attr.Value{types.StringValue("prod"), types.StringValue("web")}),
		},
		{
			name: "relation list of objects",
			attr: meta.Attribute{Name: "asns", Type: meta.TypeListInt, Kind: meta.KindRelationList},
			raw:  mustJSON(t, `[{"id":7,"asn":65000},{"id":9,"asn":65001}]`),
			want: types.SetValueMust(types.Int64Type, []attr.Value{types.Int64Value(7), types.Int64Value(9)}),
		},
		{
			name: "relation list of ints",
			attr: meta.Attribute{Name: "tagged_vlans", Type: meta.TypeListInt, Kind: meta.KindRelationList},
			raw:  mustJSON(t, `[3, 5]`),
			want: types.SetValueMust(types.Int64Type, []attr.Value{types.Int64Value(3), types.Int64Value(5)}),
		},
		{
			name: "json object",
			attr: meta.Attribute{Name: "custom_fields", Type: meta.TypeJSON, Kind: meta.KindJSON},
			raw:  mustJSON(t, `{"owner": "team-a"}`),
			want: jsontypes.NewNormalizedValue(`{"owner":"team-a"}`),
		},
		{
			name: "string list",
			attr: meta.Attribute{Name: "event_types", Type: meta.TypeListString, Kind: meta.KindScalar},
			raw:  mustJSON(t, `["object_created","object_updated"]`),
			want: types.ListValueMust(types.StringType, []attr.Value{types.StringValue("object_created"), types.StringValue("object_updated")}),
		},
		{
			name: "float scalar",
			attr: meta.Attribute{Name: "position", Type: meta.TypeFloat, Kind: meta.KindScalar},
			raw:  10.5,
			want: types.Float64Value(10.5),
		},
		{
			name: "bool scalar",
			attr: meta.Attribute{Name: "is_pool", Type: meta.TypeBool, Kind: meta.KindScalar},
			raw:  true,
			want: types.BoolValue(true),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := jsonToValue(tc.attr, tc.raw)
			if err != nil {
				t.Fatalf("jsonToValue: %v", err)
			}
			if !got.Equal(tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestValueToJSON(t *testing.T) {
	tags, err := valueToJSON(
		meta.Attribute{Name: "tags", Type: meta.TypeListString, Kind: meta.KindTags},
		types.SetValueMust(types.StringType, []attr.Value{types.StringValue("web"), types.StringValue("prod")}),
	)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(tags)
	// Sorted by name for deterministic requests.
	if string(encoded) != `[{"name":"prod"},{"name":"web"}]` {
		t.Errorf("tags encoded as %s", encoded)
	}

	ids, err := valueToJSON(
		meta.Attribute{Name: "tagged_vlans", Type: meta.TypeListInt, Kind: meta.KindRelationList},
		types.SetValueMust(types.Int64Type, []attr.Value{types.Int64Value(9), types.Int64Value(3)}),
	)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ = json.Marshal(ids)
	if string(encoded) != `[3,9]` {
		t.Errorf("relation list encoded as %s", encoded)
	}

	raw, err := valueToJSON(
		meta.Attribute{Name: "custom_fields", Type: meta.TypeJSON, Kind: meta.KindJSON},
		jsontypes.NewNormalizedValue(`{"a": 1}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ = json.Marshal(raw)
	if string(encoded) != `{"a":1}` {
		t.Errorf("json encoded as %s", encoded)
	}
}

func TestRawEqualsFilterValue(t *testing.T) {
	a := meta.Attribute{Name: "serial", Type: meta.TypeString, Kind: meta.KindScalar}
	if !rawEqualsFilterValue(a, "AB123", "AB123") {
		t.Error("string equality failed")
	}
	if rawEqualsFilterValue(a, "AB123", "ab123") {
		t.Error("case-sensitive comparison expected")
	}
	if !rawEqualsFilterValue(a, float64(42), "42") {
		t.Error("numeric comparison failed")
	}
	if !rawEqualsFilterValue(a, mustJSON(t, `{"value": "active", "label": "Active"}`), "active") {
		t.Error("choice object comparison failed")
	}
	if !rawEqualsFilterValue(a, mustJSON(t, `{"id": 7, "name": "x"}`), "7") {
		t.Error("relation object comparison failed")
	}
	if rawEqualsFilterValue(a, nil, "x") {
		t.Error("nil should not match")
	}
}

// TestCatalogIntegrity asserts core invariants of the embedded catalog.
func TestCatalogIntegrity(t *testing.T) {
	c := Catalog()
	if c.NetBoxVersion == "" {
		t.Fatal("catalog has no NetBox version")
	}
	if len(c.Resources) < 100 {
		t.Fatalf("expected 100+ object types, got %d", len(c.Resources))
	}
	for _, r := range c.Resources {
		if _, ok := r.Attr("id"); !ok {
			t.Errorf("%s: no id attribute", r.Name)
		}
		seen := map[string]bool{}
		for _, a := range r.Attributes {
			if seen[a.Name] {
				t.Errorf("%s: duplicate attribute %q", r.Name, a.Name)
			}
			seen[a.Name] = true
			switch a.Name {
			case attrIdentityField, attrRetainOnDelete, attrClearFields, attrMatch:
				t.Errorf("%s: attribute %q collides with an engine meta attribute", r.Name, a.Name)
			}
		}
	}
}
