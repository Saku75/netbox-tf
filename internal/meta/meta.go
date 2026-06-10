// Package meta defines the resource catalog that drives the generic NetBox
// provider engine. The catalog is generated from the NetBox OpenAPI schema by
// tools/generate and embedded into the provider binary.
package meta

import (
	"encoding/json"
	"fmt"
	"sort"
)

// Kind describes how an attribute maps between Terraform values and the
// NetBox REST API representation.
type Kind string

const (
	// KindScalar round-trips as-is (string/int/float/bool, including dates).
	KindScalar Kind = "scalar"
	// KindChoice is written as an enum string and read back as a
	// {value, label} object from which the value is extracted.
	KindChoice Kind = "choice"
	// KindRelation is a foreign key: written as a numeric object ID, read
	// back as a nested brief object from which the ID is extracted.
	KindRelation Kind = "relation"
	// KindRelationList is a many-to-many list of numeric object IDs, read
	// back as a list of nested brief objects.
	KindRelationList Kind = "relation_list"
	// KindTags is the NetBox tag list: written as [{"name": ...}], read
	// back as nested tag objects from which names are extracted.
	KindTags Kind = "tags"
	// KindJSON is an arbitrary JSON subtree (custom_fields, cable
	// terminations, config contexts, ...) modeled as a normalized JSON
	// string in Terraform.
	KindJSON Kind = "json"
)

// Type is the Terraform value type of an attribute.
type Type string

const (
	TypeString     Type = "string"
	TypeInt        Type = "int64"
	TypeFloat      Type = "float64"
	TypeBool       Type = "bool"
	TypeListString Type = "list_string"
	TypeListInt    Type = "list_int64"
	TypeJSON       Type = "json"
)

// Mode describes how the attribute participates in configuration.
type Mode string

const (
	ModeRequired Mode = "required"
	// ModeOptionalComputed is a writable attribute that the server may
	// default or normalize.
	ModeOptionalComputed Mode = "optional_computed"
	// ModeComputed is read-only.
	ModeComputed Mode = "computed"
)

// Attribute describes one field of a NetBox object type.
type Attribute struct {
	Name string `json:"name"`
	// APIName is the JSON field name in the NetBox API when it differs
	// from Name (e.g. Terraform-reserved words like "provider" are
	// renamed in the Terraform schema).
	APIName     string   `json:"api_name,omitempty"`
	Type        Type     `json:"type"`
	Kind        Kind     `json:"kind"`
	Mode        Mode     `json:"mode"`
	Nullable    bool     `json:"nullable,omitempty"`
	WriteOnly   bool     `json:"write_only,omitempty"`
	Choices     []string `json:"choices,omitempty"`
	Filterable  bool     `json:"filterable,omitempty"`
	Sensitive   bool     `json:"sensitive,omitempty"`
	Description string   `json:"description,omitempty"`
}

// Writable reports whether the attribute is sent to the API on create/update.
func (a Attribute) Writable() bool { return a.Mode != ModeComputed }

// Field returns the JSON field name used by the NetBox API.
func (a Attribute) Field() string {
	if a.APIName != "" {
		return a.APIName
	}
	return a.Name
}

// Resource describes one NetBox object type (API endpoint family).
type Resource struct {
	// Name is the type name without the provider prefix, e.g. "dcim_device".
	Name string `json:"name"`
	// Path is the API path below /api/, e.g. "dcim/devices".
	Path string `json:"path"`
	// Description is a human readable description of the object type.
	Description string `json:"description,omitempty"`
	// HasCreate/HasUpdate/HasDelete indicate full resource support; types
	// without them are exposed as data sources only.
	HasCreate bool `json:"has_create"`
	HasUpdate bool `json:"has_update"`
	HasDelete bool `json:"has_delete"`

	Attributes []Attribute `json:"attributes"`
}

// IsResource reports whether the type supports full CRUD and is exposed as a
// Terraform managed resource (in addition to data sources).
func (r Resource) IsResource() bool { return r.HasCreate && r.HasUpdate && r.HasDelete }

// Attr returns the attribute with the given name.
func (r Resource) Attr(name string) (Attribute, bool) {
	for _, a := range r.Attributes {
		if a.Name == name {
			return a, true
		}
	}
	return Attribute{}, false
}

// Catalog is the full set of object types generated from the OpenAPI schema.
type Catalog struct {
	NetBoxVersion string     `json:"netbox_version"`
	Resources     []Resource `json:"resources"`
}

// Load parses a catalog from JSON and validates basic invariants.
func Load(data []byte) (*Catalog, error) {
	var c Catalog
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("parsing resource catalog: %w", err)
	}
	seen := make(map[string]bool, len(c.Resources))
	for _, r := range c.Resources {
		if seen[r.Name] {
			return nil, fmt.Errorf("duplicate resource name %q in catalog", r.Name)
		}
		seen[r.Name] = true
		if r.Path == "" {
			return nil, fmt.Errorf("resource %q has no path", r.Name)
		}
	}
	sort.Slice(c.Resources, func(i, j int) bool { return c.Resources[i].Name < c.Resources[j].Name })
	return &c, nil
}
