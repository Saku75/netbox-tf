// Command generate builds the provider's resource catalog from a NetBox
// OpenAPI schema. Run it whenever the vendored schema is updated:
//
//	go run ./tools/generate -spec api/openapi.json -out internal/provider/catalog.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/saku75/netbox-tf/internal/meta"
)

type oaSchema struct {
	Ref                  string               `json:"$ref"`
	Type                 string               `json:"type"`
	Format               string               `json:"format"`
	Nullable             bool                 `json:"nullable"`
	ReadOnly             bool                 `json:"readOnly"`
	WriteOnly            bool                 `json:"writeOnly"`
	Description          string               `json:"description"`
	Title                string               `json:"title"`
	Enum                 []any                `json:"enum"`
	Items                *oaSchema            `json:"items"`
	Properties           map[string]*oaSchema `json:"properties"`
	Required             []string             `json:"required"`
	AllOf                []*oaSchema          `json:"allOf"`
	OneOf                []*oaSchema          `json:"oneOf"`
	AdditionalProperties json.RawMessage      `json:"additionalProperties"`
}

type oaParameter struct {
	Name   string    `json:"name"`
	In     string    `json:"in"`
	Schema *oaSchema `json:"schema"`
}

type oaMedia struct {
	Schema *oaSchema `json:"schema"`
}

type oaBody struct {
	Content map[string]oaMedia `json:"content"`
}

type oaOperation struct {
	Description string             `json:"description"`
	Parameters  []oaParameter      `json:"parameters"`
	RequestBody *oaBody            `json:"requestBody"`
	Responses   map[string]*oaBody `json:"responses"`
}

type oaSpec struct {
	Info struct {
		Version string `json:"version"`
	} `json:"info"`
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas map[string]*oaSchema `json:"schemas"`
	} `json:"components"`
}

type generator struct {
	spec     *oaSpec
	report   *strings.Builder
	jsonAttr int
}

func main() {
	specPath := flag.String("spec", "api/openapi.json", "path to the NetBox OpenAPI schema (JSON)")
	outPath := flag.String("out", "internal/provider/catalog.json", "output catalog path")
	flag.Parse()

	raw, err := os.ReadFile(*specPath)
	if err != nil {
		fatal("reading spec: %v", err)
	}
	var spec oaSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		fatal("parsing spec: %v", err)
	}

	g := &generator{spec: &spec, report: &strings.Builder{}}
	catalog, err := g.build()
	if err != nil {
		fatal("building catalog: %v", err)
	}

	out, err := json.MarshalIndent(catalog, "", " ")
	if err != nil {
		fatal("encoding catalog: %v", err)
	}
	out = append(out, '\n')
	if err := os.WriteFile(*outPath, out, 0o644); err != nil {
		fatal("writing catalog: %v", err)
	}

	nRes, nDS := 0, 0
	for _, r := range catalog.Resources {
		if r.IsResource() {
			nRes++
		} else {
			nDS++
		}
	}
	fmt.Fprintf(os.Stderr, "NetBox %s: %d object types (%d full resources, %d data-source-only)\n",
		catalog.NetBoxVersion, len(catalog.Resources), nRes, nDS)
	fmt.Fprint(os.Stderr, g.report.String())
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "generate: "+format+"\n", args...)
	os.Exit(1)
}

var (
	collectionRe = regexp.MustCompile(`^/api/([a-z0-9-]+)/([a-z0-9-]+)/$`)
	briefRefRe   = regexp.MustCompile(`^#/components/schemas/(Brief|Nested)[A-Za-z0-9]+(Request)?$`)
)

// Attribute names that collide with Terraform meta-arguments or with the
// engine's own meta attributes and therefore get renamed in the Terraform
// schema (APIName keeps the wire name).
var reservedNames = map[string]bool{
	"count": true, "connection": true, "depends_on": true, "for_each": true,
	"lifecycle": true, "provider": true, "provisioner": true,
	"identity_field": true, "retain_on_delete": true,
	"match": true, "filters": true, "extra_query": true, "limit": true, "items": true,
}

// Read-only bookkeeping fields that add churn without value.
var skippedFields = map[string]bool{
	"url": true, "display": true, "display_url": true,
	"created": true, "last_updated": true,
}

func (g *generator) build() (*meta.Catalog, error) {
	catalog := &meta.Catalog{NetBoxVersion: g.spec.Info.Version}

	paths := make([]string, 0, len(g.spec.Paths))
	for p := range g.spec.Paths {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	seen := map[string]string{}
	for _, p := range paths {
		m := collectionRe.FindStringSubmatch(p)
		if m == nil {
			continue
		}
		app, collection := m[1], m[2]

		colOps := g.ops(p)
		itemOps := g.ops(p + "{id}/")
		readOp := itemOps["get"]
		listOp := colOps["get"]
		if readOp == nil || listOp == nil {
			g.note("skip %s: no item GET\n", p)
			continue
		}
		// The engine addresses objects by integer ID; skip endpoints keyed
		// by anything else (e.g. RQ background task UUIDs).
		if !hasIntegerIDParam(readOp) {
			g.note("skip %s: item id is not an integer\n", p)
			continue
		}

		name := snake(app) + "_" + singular(snake(collection))
		if prev, dup := seen[name]; dup {
			return nil, fmt.Errorf("resource name collision: %s and %s both map to %q", prev, p, name)
		}
		seen[name] = p

		res := meta.Resource{
			Name:      name,
			Path:      app + "/" + collection,
			HasCreate: colOps["post"] != nil,
			HasUpdate: itemOps["patch"] != nil,
			HasDelete: itemOps["delete"] != nil,
		}

		readSchema := g.resolve(g.responseSchema(readOp))
		if readSchema == nil {
			g.note("skip %s: cannot resolve read schema\n", p)
			continue
		}
		var writeSchema *oaSchema
		if res.HasCreate {
			writeSchema = g.resolve(g.requestSchema(colOps["post"]))
			if writeSchema == nil {
				g.note("%s: cannot resolve write schema; treating as read-only\n", p)
				res.HasCreate, res.HasUpdate, res.HasDelete = false, false, false
			}
		}

		res.Description = describe(app, collection, readSchema)

		filterable := map[string]bool{}
		for _, param := range listOp.Parameters {
			if param.In == "query" {
				filterable[param.Name] = true
			}
		}

		attrs, err := g.buildAttributes(name, writeSchema, readSchema, filterable)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		res.Attributes = attrs
		catalog.Resources = append(catalog.Resources, res)
	}

	sort.Slice(catalog.Resources, func(i, j int) bool {
		return catalog.Resources[i].Name < catalog.Resources[j].Name
	})
	return catalog, nil
}

func (g *generator) buildAttributes(resName string, write, read *oaSchema, filterable map[string]bool) ([]meta.Attribute, error) {
	var attrs []meta.Attribute
	have := map[string]bool{}

	requiredSet := map[string]bool{}
	if write != nil {
		for _, r := range write.Required {
			requiredSet[r] = true
		}
	}

	var readProps map[string]*oaSchema
	if read != nil {
		readProps = read.Properties
	}

	// Writable attributes first, in sorted order.
	if write != nil {
		names := sortedKeys(write.Properties)
		for _, field := range names {
			prop := write.Properties[field]
			if g.resolve(prop) != nil && g.resolve(prop).ReadOnly {
				continue
			}
			a := g.classify(resName, field, prop, false)
			if requiredSet[field] {
				a.Mode = meta.ModeRequired
			} else {
				a.Mode = meta.ModeOptionalComputed
			}
			if _, inRead := readProps[field]; !inRead {
				a.WriteOnly = true
			}
			if prop != nil && prop.WriteOnly {
				a.WriteOnly = true
			}
			if field == "password" {
				a.Sensitive = true
			}
			a.Filterable = filterable[field]
			attrs = append(attrs, a)
			have[field] = true
		}
	}

	// Read-only attributes from the read schema.
	for _, field := range sortedKeys(readProps) {
		if have[field] || skippedFields[field] {
			continue
		}
		prop := readProps[field]
		a := g.classify(resName, field, prop, true)
		a.Mode = meta.ModeComputed
		a.Filterable = filterable[field]
		if field == "key" && strings.Contains(resName, "token") {
			a.Sensitive = true
		}
		attrs = append(attrs, a)
		have[field] = true
	}

	// Apply reserved-name renames.
	for i := range attrs {
		if !reservedNames[attrs[i].Name] {
			continue
		}
		newName := attrs[i].Name + "_attr"
		if attrs[i].Kind == meta.KindRelation {
			newName = attrs[i].Name + "_id"
		}
		if have[newName] {
			return nil, fmt.Errorf("cannot rename reserved attribute %q: %q already exists", attrs[i].Name, newName)
		}
		g.note("%s: renamed attribute %q -> %q (reserved word)\n", resName, attrs[i].Name, newName)
		attrs[i].APIName = attrs[i].Name
		attrs[i].Name = newName
	}

	sort.SliceStable(attrs, func(i, j int) bool { return attrs[i].Name < attrs[j].Name })
	return attrs, nil
}

// classify maps an OpenAPI property to a catalog attribute.
func (g *generator) classify(resName, field string, prop *oaSchema, readSide bool) meta.Attribute {
	a := meta.Attribute{Name: field, Kind: meta.KindScalar, Type: meta.TypeString}
	if prop == nil {
		a.Kind = meta.KindJSON
		a.Type = meta.TypeJSON
		return a
	}

	resolved := g.resolve(prop)
	if resolved == nil {
		resolved = prop
	}
	a.Nullable = prop.Nullable || resolved.Nullable
	a.Description = firstNonEmpty(cleanDescription(prop.Description), cleanDescription(resolved.Description), prop.Title, resolved.Title)

	// Foreign keys on the write side: oneOf [integer, Brief*Request].
	if rel, nullable := g.relationFromOneOf(prop); rel {
		a.Kind = meta.KindRelation
		a.Type = meta.TypeInt
		a.Nullable = a.Nullable || nullable
		return a
	}

	// Foreign keys on the read side: $ref/allOf to a Brief* object.
	if readSide {
		if ref := refName(prop); ref != "" && briefRefRe.MatchString("#/components/schemas/"+ref) {
			a.Kind = meta.KindRelation
			a.Type = meta.TypeInt
			return a
		}
	}

	// Choice objects on the read side: {value: enum, label}.
	if resolved.Type == "object" && resolved.Properties != nil {
		if val, ok := resolved.Properties["value"]; ok {
			if _, hasLabel := resolved.Properties["label"]; hasLabel && len(g.resolve(val).Enum) > 0 {
				return g.choiceAttr(a, g.resolve(val))
			}
		}
		// Brief-style nested object with an id: treat as relation.
		if _, hasID := resolved.Properties["id"]; hasID && readSide {
			a.Kind = meta.KindRelation
			a.Type = meta.TypeInt
			return a
		}
	}

	// Inline enums (write side choices).
	if len(resolved.Enum) > 0 && resolved.Type != "object" {
		return g.choiceAttr(a, resolved)
	}

	switch resolved.Type {
	case "string":
		a.Type = meta.TypeString
		return a
	case "integer":
		a.Type = meta.TypeInt
		return a
	case "number":
		a.Type = meta.TypeFloat
		return a
	case "boolean":
		a.Type = meta.TypeBool
		return a
	case "array":
		return g.arrayAttr(a, resolved)
	}

	// Untyped or free-form objects (custom_fields, config contexts, ...).
	a.Kind = meta.KindJSON
	a.Type = meta.TypeJSON
	g.jsonAttr++
	return a
}

func (g *generator) choiceAttr(a meta.Attribute, sch *oaSchema) meta.Attribute {
	a.Kind = meta.KindChoice
	a.Type = meta.TypeString
	if sch.Type == "integer" {
		a.Type = meta.TypeInt
	} else if sch.Type == "number" {
		a.Type = meta.TypeFloat
	}
	for _, e := range sch.Enum {
		switch v := e.(type) {
		case nil:
			a.Nullable = true
		case string:
			a.Choices = append(a.Choices, v)
		case float64:
			// Numeric enums (e.g. address family) need no validator.
		default:
		}
	}
	if a.Type != meta.TypeString {
		a.Choices = nil
	}
	return a
}

func (g *generator) arrayAttr(a meta.Attribute, sch *oaSchema) meta.Attribute {
	items := sch.Items
	resolvedItems := g.resolve(items)
	if resolvedItems == nil {
		a.Kind = meta.KindJSON
		a.Type = meta.TypeJSON
		g.jsonAttr++
		return a
	}

	if a.Name == "tags" {
		a.Kind = meta.KindTags
		a.Type = meta.TypeListString
		return a
	}

	switch resolvedItems.Type {
	case "integer":
		a.Kind = meta.KindRelationList
		a.Type = meta.TypeListInt
		return a
	case "string":
		a.Kind = meta.KindScalar
		a.Type = meta.TypeListString
		return a
	case "object":
		if _, hasID := resolvedItems.Properties["id"]; hasID {
			if ref := refName(items); ref != "" && briefRefRe.MatchString("#/components/schemas/"+ref) {
				a.Kind = meta.KindRelationList
				a.Type = meta.TypeListInt
				return a
			}
		}
	}
	a.Kind = meta.KindJSON
	a.Type = meta.TypeJSON
	g.jsonAttr++
	return a
}

// relationFromOneOf detects the writable FK shape oneOf[integer, Brief*Request].
func (g *generator) relationFromOneOf(prop *oaSchema) (isRelation, nullable bool) {
	if prop == nil || len(prop.OneOf) == 0 {
		return false, false
	}
	hasInt, hasBrief := false, false
	for _, branch := range prop.OneOf {
		b := branch
		if len(branch.AllOf) == 1 && branch.Ref == "" {
			if branch.Nullable {
				nullable = true
			}
			b = branch.AllOf[0]
		}
		switch {
		case b.Type == "integer":
			hasInt = true
		case b.Ref != "" && briefRefRe.MatchString(b.Ref):
			hasBrief = true
		}
		if branch.Nullable {
			nullable = true
		}
	}
	return hasInt && hasBrief, nullable || prop.Nullable
}

// resolve follows $ref and flattens allOf wrappers.
func (g *generator) resolve(s *oaSchema) *oaSchema {
	for range 16 {
		if s == nil {
			return nil
		}
		if s.Ref != "" {
			target := g.lookup(s.Ref)
			if target == nil {
				return nil
			}
			s = target
			continue
		}
		if len(s.AllOf) > 0 {
			merged := *s
			merged.AllOf = nil
			base := g.resolve(s.AllOf[0])
			if base != nil {
				if merged.Type == "" {
					merged.Type = base.Type
				}
				if merged.Properties == nil {
					merged.Properties = base.Properties
				}
				if merged.Enum == nil {
					merged.Enum = base.Enum
				}
				if merged.Items == nil {
					merged.Items = base.Items
				}
				if merged.Description == "" {
					merged.Description = base.Description
				}
				merged.Nullable = merged.Nullable || base.Nullable
			}
			s = &merged
			continue
		}
		return s
	}
	return s
}

func (g *generator) lookup(ref string) *oaSchema {
	name := strings.TrimPrefix(ref, "#/components/schemas/")
	return g.spec.Components.Schemas[name]
}

func refName(s *oaSchema) string {
	if s == nil {
		return ""
	}
	if s.Ref != "" {
		return strings.TrimPrefix(s.Ref, "#/components/schemas/")
	}
	if len(s.AllOf) == 1 && s.AllOf[0].Ref != "" {
		return strings.TrimPrefix(s.AllOf[0].Ref, "#/components/schemas/")
	}
	return ""
}

// requestSchema extracts the JSON request schema of an operation, unwrapping
// the NetBox bulk-POST oneOf[single, array] wrapper.
func (g *generator) requestSchema(op *oaOperation) *oaSchema {
	if op == nil || op.RequestBody == nil {
		return nil
	}
	media, ok := op.RequestBody.Content["application/json"]
	if !ok {
		return nil
	}
	s := media.Schema
	if s == nil {
		return nil
	}
	if len(s.OneOf) > 0 {
		for _, branch := range s.OneOf {
			if branch.Type != "array" {
				return branch
			}
		}
	}
	return s
}

func (g *generator) responseSchema(op *oaOperation) *oaSchema {
	if op == nil {
		return nil
	}
	for _, status := range []string{"200", "201"} {
		if body, ok := op.Responses[status]; ok && body != nil {
			if media, ok := body.Content["application/json"]; ok {
				return media.Schema
			}
		}
	}
	return nil
}

func (g *generator) ops(path string) map[string]*oaOperation {
	out := map[string]*oaOperation{}
	raw, ok := g.spec.Paths[path]
	if !ok {
		return out
	}
	for method, opRaw := range raw {
		switch method {
		case "get", "post", "put", "patch", "delete":
			var op oaOperation
			if err := json.Unmarshal(opRaw, &op); err == nil {
				out[method] = &op
			}
		}
	}
	return out
}

func (g *generator) note(format string, args ...any) {
	fmt.Fprintf(g.report, format, args...)
}

func hasIntegerIDParam(op *oaOperation) bool {
	for _, p := range op.Parameters {
		if p.In == "path" && p.Name == "id" {
			return p.Schema != nil && p.Schema.Type == "integer"
		}
	}
	return false
}

func describe(app, collection string, read *oaSchema) string {
	human := strings.ReplaceAll(singular(snake(collection)), "_", " ")
	desc := fmt.Sprintf("NetBox %s %s (`/api/%s/%s/`).", app, human, app, collection)
	if read != nil && read.Description != "" {
		desc += " " + cleanDescription(read.Description)
	}
	return desc
}

func cleanDescription(d string) string {
	// Choice descriptions enumerate every value over many lines; keep the
	// first line only.
	line, _, _ := strings.Cut(strings.TrimSpace(d), "\n")
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "* `") {
		return ""
	}
	// Drop DRF serializer-implementation docstrings that leak into the
	// schema; they describe Python classes, not the object type.
	if strings.Contains(strings.ToLower(line), "serializer") {
		return ""
	}
	return line
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

func snake(kebab string) string {
	return strings.ReplaceAll(kebab, "-", "_")
}

// singular converts a NetBox collection name (snake case) to singular form.
func singular(s string) string {
	switch {
	case strings.HasSuffix(s, "chassis"):
		return s
	case strings.HasSuffix(s, "ies"):
		return s[:len(s)-3] + "y"
	case strings.HasSuffix(s, "xes"):
		return s[:len(s)-2]
	case strings.HasSuffix(s, "sses"):
		return s[:len(s)-2]
	case strings.HasSuffix(s, "s"):
		return s[:len(s)-1]
	}
	return s
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
