// Command pdb-schema-generate reads the hand-curated schema/peeringdb.json
// and writes the entgo schema files. It writes one file for each PeeringDB
// type, named for the model in lower case (for example
// ent/schema/networkixlan.go), and the shared ent/schema/types.go.
//
// The tool overwrites these files on every run and removes hand edits.
// Put hand-written schema methods in sibling files named
// {type}_{method}.go, for example ent/schema/poc_policy.go.
// ent/generate.go runs this tool in its first go:generate step.
//
// Usage:
//
//	pdb-schema-generate <schema.json> [output-dir]
//
// The default output-dir is "ent/schema", relative to the working
// directory. The tool formats the generated files with go/format.
package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"go/format"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/template"
	"unicode"
)

// Schema is the top-level intermediate JSON representation.
type Schema struct {
	Version     string                `json:"version"`
	ExtractedAt string                `json:"extracted_at"`
	SourcePath  string                `json:"source_path"`
	ObjectTypes map[string]ObjectType `json:"object_types"`
}

// ObjectType describes a single PeeringDB object type.
type ObjectType struct {
	ModelName      string                  `json:"model_name"`
	APIPath        string                  `json:"api_path"`
	BaseClasses    []string                `json:"base_classes,omitempty"`
	Fields         map[string]FieldDef     `json:"fields"`
	ComputedFields []string                `json:"computed_fields,omitempty"`
	Relationships  map[string]Relationship `json:"relationships,omitempty"`
}

// FieldDef describes a single field within an object type.
type FieldDef struct {
	Type       string `json:"type"`
	MaxLength  int    `json:"max_length,omitempty"`
	Required   bool   `json:"required"`
	Unique     bool   `json:"unique,omitempty"`
	Nullable   bool   `json:"nullable,omitempty"`
	ReadOnly   bool   `json:"read_only"`
	Deprecated bool   `json:"deprecated"`
	HelpText   string `json:"help_text,omitempty"`
	Default    any    `json:"default"`
	References string `json:"references,omitempty"`
}

// Relationship describes a relationship between object types.
type Relationship struct {
	Target string `json:"target"`
	Type   string `json:"type"`
	Field  string `json:"field"`
}

// modelNameOverrides maps JSON schema model names (derived from Python) to
// the Go type names used in the committed ent schemas.
var modelNameOverrides = map[string]string{
	"IXLan":          "IxLan",
	"IXPrefix":       "IxPrefix",
	"IXFacility":     "IxFacility",
	"NetworkIXLan":   "NetworkIxLan",
	"NetworkContact": "Poc",
}

// resolveModelName converts a JSON schema model name to the Go type name.
func resolveModelName(jsonName string) string {
	if override, ok := modelNameOverrides[jsonName]; ok {
		return override
	}
	return jsonName
}

// synthesizeReverseEdges ensures every many_to_one relationship has a
// corresponding one_to_many on the target type. The JSON schema from
// pdb-schema-extract may omit reverse edges when only the FK side is
// defined in the Python model.
func synthesizeReverseEdges(schema *Schema) {
	for sourceAPI, sourceOT := range schema.ObjectTypes {
		for _, rel := range sourceOT.Relationships {
			if rel.Type != "many_to_one" {
				continue
			}
			targetOT, ok := schema.ObjectTypes[rel.Target]
			if !ok {
				continue
			}
			// Check if target already has a one_to_many back to source.
			hasReverse := false
			for _, tRel := range targetOT.Relationships {
				if tRel.Type == "one_to_many" && tRel.Target == sourceAPI {
					hasReverse = true
					break
				}
			}
			if hasReverse {
				continue
			}
			// Synthesize the reverse edge.
			edgeName := simplePlural(toSnakeCase(sourceOT.ModelName))
			if targetOT.Relationships == nil {
				targetOT.Relationships = make(map[string]Relationship)
			}
			targetOT.Relationships[edgeName] = Relationship{
				Target: sourceAPI,
				Type:   "one_to_many",
				Field:  rel.Field,
			}
			schema.ObjectTypes[rel.Target] = targetOT
		}
	}
}

// simplePlural applies basic English pluralization rules.
func simplePlural(s string) string {
	if strings.HasSuffix(s, "y") && len(s) > 1 {
		// consonant + y → ies (e.g., facility → facilities)
		prev := s[len(s)-2]
		if prev != 'a' && prev != 'e' && prev != 'i' && prev != 'o' && prev != 'u' {
			return s[:len(s)-1] + "ies"
		}
	}
	if strings.HasSuffix(s, "s") || strings.HasSuffix(s, "x") || strings.HasSuffix(s, "z") ||
		strings.HasSuffix(s, "sh") || strings.HasSuffix(s, "ch") {
		return s + "es"
	}
	return s + "s"
}

// filterableStringFields is the set of string field names that receive
// entrest.FilterGroupEqual | entrest.FilterGroupArray annotations.
// Applies to both regular and computed fields.
var filterableStringFields = map[string]bool{
	"name": true, "aka": true, "name_long": true,
	"city": true, "state": true, "country": true,
	"role": true, "visible": true, "email": true,
}

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: pdb-schema-generate <schema.json> [output-dir]")
	}
	schemaPath := os.Args[1]
	outputDir := "ent/schema"
	if len(os.Args) > 2 {
		outputDir = os.Args[2]
	}

	schema, err := loadSchema(schemaPath)
	if err != nil {
		log.Fatalf("load schema: %v", err)
	}

	// Resolve model names before generation.
	for key, ot := range schema.ObjectTypes {
		ot.ModelName = resolveModelName(ot.ModelName)
		schema.ObjectTypes[key] = ot
	}

	// Synthesize missing reverse (one_to_many) relationships.
	// The JSON schema may omit reverse edges when only the FK side is defined.
	synthesizeReverseEdges(schema)

	if err := os.MkdirAll(outputDir, 0o750); err != nil {
		log.Fatalf("create output dir: %v", err)
	}

	for typeName, typeDef := range schema.ObjectTypes {
		code, err := generateEntSchema(typeName, typeDef, schema)
		if err != nil {
			log.Fatalf("generate schema for %s: %v", typeName, err)
		}
		filename := filepath.Join(outputDir, strings.ToLower(typeDef.ModelName)+".go")
		if err := os.WriteFile(filename, code, 0o600); err != nil {
			log.Fatalf("write %s: %v", filename, err)
		}
		log.Printf("wrote %s", filename)
	}

	// Generate shared types file.
	typesCode, err := generateTypesFile(hasFieldType(schema, "json_object"))
	if err != nil {
		log.Fatalf("generate types.go: %v", err)
	}
	typesPath := filepath.Join(outputDir, "types.go")
	if err := os.WriteFile(typesPath, typesCode, 0o600); err != nil {
		log.Fatalf("write %s: %v", typesPath, err)
	}
	log.Printf("wrote %s", typesPath)
}

// loadSchema reads and parses a JSON schema file.
func loadSchema(path string) (*Schema, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var schema Schema
	if err := json.Unmarshal(data, &schema); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &schema, nil
}

// entSchemaData holds template data for generating an entgo schema file.
type entSchemaData struct {
	ModelName      string
	APIPath        string
	Fields         []entFieldData
	ComputedFields []entFieldData
	Edges          []entEdgeData
	Indexes        []string
	HasEdges       bool
	HasJSON        bool
	HasSocialMedia bool
	StatusComment  string
}

// defaultStatusComment is the comment of the common status field.
const defaultStatusComment = "Record status"

// statusComments overrides defaultStatusComment by API path. The status
// field comes from the template, not from peeringdb.json, so its text
// is curated here.
var statusComments = map[string]string{
	// upstream 2.83.0 serializers.py:3059-3066 (NetworkIXLanSerializer.status)
	"netixlan": "Connection state: `ok` and `not-operational` are published, `pending` awaits approval, and `deleted` is removed",
}

// computedComments gives the comment of a computed field by
// "<api path>.<field>". The comment becomes the GraphQL and OpenAPI
// field description. A field without an entry gets its title-cased name.
// The text follows the upstream 2.83.0 help_text in models.py and
// serializers.py. On netfac, ixfac and carrierfac, name, city and country
// are values of the facility, not of the network, exchange or carrier.
var computedComments = map[string]string{
	"campus.org_name":              "Name of the organization this record belongs to",
	"carrier.org_name":             "Name of the organization this record belongs to",
	"carrier.fac_count":            "Number of facilities for this carrier",
	"carrierfac.name":              "Name of the facility this record refers to",
	"fac.org_name":                 "Name of the organization this record belongs to",
	"fac.net_count":                "Number of networks at this facility",
	"fac.ix_count":                 "Number of exchanges at this facility",
	"fac.carrier_count":            "Number of carriers at this facility",
	"ix.net_count":                 "Number of networks at this exchange",
	"ix.fac_count":                 "Number of facilities at this exchange",
	"ix.ixf_import_request":        "Time of the most recent manual IX-F import request",
	"ix.ixf_import_request_status": "Status of the manual IX-F import request",
	"ixfac.name":                   "Name of the facility this record refers to",
	"ixfac.city":                   "City of the facility this record refers to",
	"ixfac.country":                "Country code of the facility this record refers to",
	"net.ix_count":                 "Number of exchanges at this network",
	"net.fac_count":                "Number of facilities at this network",
	"net.netixlan_updated":         "Time the most recently changed exchange connection (`netixlan`) of this network was updated",
	"net.netfac_updated":           "Time the most recently changed facility presence (`netfac`) of this network was updated",
	"net.poc_updated":              "Time the most recently changed point of contact (`poc`) of this network was updated",
	"netfac.name":                  "Name of the facility this record refers to",
	"netfac.city":                  "City of the facility this record refers to",
	"netfac.country":               "Country code of the facility this record refers to",
	"netixlan.name":                "Name of the exchange, with the LAN name after a colon when the LAN has a name",
}

// computedComment returns the comment of the computed field name on the
// type at apiPath.
func computedComment(apiPath, name string) string {
	return cmp.Or(computedComments[apiPath+"."+name], toTitleCase(name)) + " (computed)"
}

// entFieldData represents a single entgo field definition.
type entFieldData struct {
	Name     string
	Code     string // The Go code for this field definition.
	IsFK     bool
	FKTarget string
}

// entEdgeData represents a single entgo edge definition.
type entEdgeData struct {
	Code string
}

// generateEntSchema produces Go source for a single entgo schema.
func generateEntSchema(apiPath string, ot ObjectType, schema *Schema) ([]byte, error) {
	data := entSchemaData{
		ModelName:     ot.ModelName,
		APIPath:       apiPath,
		StatusComment: cmp.Or(statusComments[apiPath], defaultStatusComment),
	}

	// Sort field names for deterministic output.
	fieldNames := sortedFieldNames(ot.Fields)

	// Generate field definitions.
	for _, name := range fieldNames {
		fd := ot.Fields[name]
		code := generateFieldCode(name, fd)
		isFK := fd.References != ""
		ef := entFieldData{
			Name:     name,
			Code:     code,
			IsFK:     isFK,
			FKTarget: fd.References,
		}
		data.Fields = append(data.Fields, ef)
		if fd.Type == "json_array" || fd.Type == "json_object" {
			data.HasJSON = true
			if name == "social_media" {
				data.HasSocialMedia = true
			}
		}
	}

	// Generate computed fields.
	for _, cf := range ot.ComputedFields {
		code := generateComputedFieldCode(cf, apiPath)
		data.ComputedFields = append(data.ComputedFields, entFieldData{
			Name: cf,
			Code: code,
		})
	}

	// Generate edges from relationships.
	for _, rel := range sortedRelationships(ot.Relationships) {
		edgeCode := generateEdgeCode(rel.name, rel.rel, ot, schema)
		if edgeCode != "" {
			data.Edges = append(data.Edges, entEdgeData{Code: edgeCode})
			data.HasEdges = true
		}
	}

	// Generate indexes.
	data.Indexes = generateIndexes(apiPath, ot)

	// Render template.
	var buf bytes.Buffer
	funcMap := template.FuncMap{
		"toLower": strings.ToLower,
	}
	tmpl, err := template.New("schema").Funcs(funcMap).Parse(schemaTemplate)
	if err != nil {
		return nil, fmt.Errorf("parse template: %w", err)
	}
	if err := tmpl.Execute(&buf, data); err != nil {
		return nil, fmt.Errorf("execute template: %w", err)
	}

	// Format the generated code.
	formatted, err := format.Source(buf.Bytes())
	if err != nil {
		return nil, fmt.Errorf("format source for %s: %w\n\nRaw source:\n%s", ot.ModelName, err, buf.String())
	}
	return formatted, nil
}

// generateFieldCode produces the Go code for a single entgo field definition.
// stringFieldModifiers derives the three interlocking modifiers for a
// generated string field from (name, Required, Nullable, References):
//
//   - notEmpty: only identity-style fields (isNameField) that are
//     required, non-nullable, non-FK, AND not on the tombstone-scrub
//     list get NotEmpty(). Upstream ?since= responses emit
//     status='deleted' tombstones with PII-scrubbed empty strings
//     (observed live 2026-04-26) and with a null prefix (2026-09-25),
//     so NotEmpty() on "name"/"role"/"prefix" would abort the sync
//     cycle at the upsert builder. See isTombstoneVulnerableField for
//     the drop list.
//   - optional: for a read-only mirror, Django form-validation
//     Required does not translate to a storage constraint -- every
//     non-name string field is Optional, as is any nullable or
//     non-required name field.
//   - defaultEmpty: required non-name, non-nullable string fields get
//     Default("") so the mirror can upsert rows the upstream form
//     would have rejected. An explicit fd.Default (checked by the
//     caller first) takes precedence.
func stringFieldModifiers(name string, fd FieldDef) (notEmpty, optional, defaultEmpty bool) {
	notEmpty = fd.Required && !fd.Nullable && fd.References == "" &&
		isNameField(name) && !isTombstoneVulnerableField(name)
	optional = !isNameField(name) || !fd.Required || fd.Nullable
	defaultEmpty = fd.Required && !fd.Nullable && !isNameField(name)
	return notEmpty, optional, defaultEmpty
}

func generateFieldCode(name string, fd FieldDef) string {
	var b strings.Builder

	switch fd.Type {
	case "string":
		fmt.Fprintf(&b, "field.String(%q)", name)
		notEmpty, optional, defaultEmpty := stringFieldModifiers(name, fd)
		if notEmpty {
			b.WriteString(".\n\t\t\tNotEmpty()")
		}
		if fd.Unique {
			b.WriteString(".\n\t\t\tUnique()")
		}
		if optional {
			b.WriteString(".\n\t\t\tOptional()")
		}
		if fd.Nullable {
			b.WriteString(".\n\t\t\tNillable()")
		}
		if fd.Default != nil && !fd.Nullable {
			fmt.Fprintf(&b, ".\n\t\t\tDefault(%q)", fmt.Sprintf("%v", fd.Default))
		} else if defaultEmpty {
			b.WriteString(".\n\t\t\tDefault(\"\")")
		}

	case "integer":
		fmt.Fprintf(&b, "field.Int(%q)", name)
		if fd.Unique {
			b.WriteString(".\n\t\t\tUnique()")
		}
		// No Positive() on asn: upstream net tombstone 21510 (deleted
		// 2019-11-22) has asn 0, and the validator would fail every sync
		// cycle that fetched it.
		if !fd.Required || fd.Nullable || fd.References != "" {
			b.WriteString(".\n\t\t\tOptional()")
		}
		if fd.Nullable || fd.References != "" {
			b.WriteString(".\n\t\t\tNillable()")
		}
		if fd.Default != nil {
			defVal := fmt.Sprintf("%v", fd.Default)
			// JSON numbers are float64.
			if f, ok := fd.Default.(float64); ok {
				defVal = fmt.Sprintf("%d", int(f))
			}
			fmt.Fprintf(&b, ".\n\t\t\tDefault(%s)", defVal)
		}

	case "float":
		fmt.Fprintf(&b, "field.Float(%q)", name)
		if !fd.Required || fd.Nullable {
			b.WriteString(".\n\t\t\tOptional()")
		}
		if fd.Nullable {
			b.WriteString(".\n\t\t\tNillable()")
		}

	case "boolean":
		fmt.Fprintf(&b, "field.Bool(%q)", name)
		if !fd.Required || fd.Nullable {
			if fd.Nullable {
				b.WriteString(".\n\t\t\tOptional()")
				b.WriteString(".\n\t\t\tNillable()")
			}
		}
		if fd.Default != nil && !fd.Nullable {
			fmt.Fprintf(&b, ".\n\t\t\tDefault(%v)", fd.Default)
		}

	case "datetime":
		fmt.Fprintf(&b, "field.Time(%q)", name)
		if !fd.Required || fd.Nullable {
			b.WriteString(".\n\t\t\tOptional()")
		}
		if fd.Nullable {
			b.WriteString(".\n\t\t\tNillable()")
		}

	case "json_array":
		if name == "social_media" {
			// SocialMedia value type lives in ent/schematypes
			// to avoid an import cycle from ent/schema's Policy() methods.
			fmt.Fprintf(&b, "field.JSON(%q, []schematypes.SocialMedia{})", name)
		} else {
			fmt.Fprintf(&b, "field.JSON(%q, []string{})", name)
		}
		b.WriteString(".\n\t\t\tOptional()")

	case "json_object":
		// An opaque document: upstream can add keys to its registry at
		// any time, so the Go type is a plain map, not a struct. There is no ent
		// Default: rows that exist before the column is added read back
		// as NULL anyway. The /api, REST, gRPC and MCP serializers render
		// nil as {}. GraphQL's nullable Map returns null (docs/API.md
		// § GraphQL).
		fmt.Fprintf(&b, "field.JSON(%q, map[string]any{})", name)
		b.WriteString(".\n\t\t\tOptional()")
	}

	// Add field-level annotations.
	b.WriteString(fieldAnnotations(name, fd))

	if fd.HelpText != "" {
		fmt.Fprintf(&b, ".\n\t\t\tComment(%q)", fd.HelpText)
	}

	return b.String()
}

const (
	fkFilterAnnotation          = "Annotations(entrest.WithFilter(entrest.FilterEQ | entrest.FilterNEQ | entrest.FilterGT | entrest.FilterGTE | entrest.FilterLT | entrest.FilterLTE | entrest.FilterIn | entrest.FilterNotIn))"
	equalArrayFilterAnnotation  = "Annotations(entrest.WithFilter(entrest.FilterGroupEqual | entrest.FilterGroupArray))"
	socialMediaSchemaAnnotation = "Annotations(entrest.WithSchema(socialMediaSchema()))"
	jsonObjectSchemaAnnotation  = "Annotations(entrest.WithSchema(jsonObjectSchema()))"
)

// filterableIntFields is the set of non-FK integer field names that receive
// the full numeric filter annotation (same as FK fields).
var filterableIntFields = map[string]bool{
	"asn": true,
}

// fieldAnnotations returns the annotation chain for a field based on its characteristics.
func fieldAnnotations(name string, fd FieldDef) string {
	// The IX-F member-list URL is redaction-gated: internal/privfield nulls
	// it for anonymous callers across every surface. Drop it from the
	// generated GraphQL WhereInput so its value cannot be filtered on -- a
	// HasPrefix/Contains/EqualFold predicate over the real column is a
	// boolean oracle that reconstructs the gated URL despite the output
	// being redacted. The field stays in the output type; only its filter
	// predicates are removed.
	if name == "ixf_ixp_member_list_url" {
		return ".\n\t\t\tAnnotations(entgql.Skip(entgql.SkipWhereInput))"
	}
	if fd.References != "" || filterableIntFields[name] {
		return ".\n\t\t\t" + fkFilterAnnotation
	}
	if name == "social_media" {
		return ".\n\t\t\t" + socialMediaSchemaAnnotation
	}
	// entrest cannot infer an OpenAPI type for a map field, and codegen
	// fails without an explicit schema.
	if fd.Type == "json_object" {
		return ".\n\t\t\t" + jsonObjectSchemaAnnotation
	}
	// "name" fields get GraphQL order-by support and REST filter annotations
	// whether or not they carry a UNIQUE constraint. Historically this branch
	// required fd.Unique, but PeeringDB introduced duplicate organization
	// display names 2026-04-04 (see schema/peeringdb.json org.name.unique=false)
	// and the GraphQL ordering affordance is independent of uniqueness.
	if name == "name" && fd.Required {
		return ".\n\t\t\tAnnotations(\n\t\t\t\tentgql.OrderField(\"NAME\"),\n\t\t\t\tentrest.WithFilter(entrest.FilterGroupEqual | entrest.FilterGroupArray),\n\t\t\t)"
	}
	if filterableStringFields[name] {
		return ".\n\t\t\t" + equalArrayFilterAnnotation
	}
	return ""
}

// generateComputedFieldCode produces entgo field code for serializer-computed fields.
func generateComputedFieldCode(name, apiPath string) string {
	var annotation string
	if filterableStringFields[name] {
		annotation = fmt.Sprintf(".\n\t\t\t%s", equalArrayFilterAnnotation)
	}

	// Infer type from field name patterns.
	switch {
	case strings.HasSuffix(name, "_count"):
		return fmt.Sprintf("field.Int(%q).\n\t\t\tOptional().\n\t\t\tDefault(0).\n\t\t\tComment(%q)", name, computedComment(apiPath, name))
	case strings.HasSuffix(name, "_updated"):
		return fmt.Sprintf("field.Time(%q).\n\t\t\tOptional().\n\t\t\tNillable().\n\t\t\tComment(%q)", name, computedComment(apiPath, name))
	case name == "org_name":
		return fmt.Sprintf("field.String(%q).\n\t\t\tOptional().\n\t\t\tDefault(\"\").\n\t\t\tComment(%q)", name, computedComment(apiPath, name))
	case name == "name" || name == "city" || name == "country":
		return fmt.Sprintf("field.String(%q).\n\t\t\tOptional().\n\t\t\tDefault(\"\")%s.\n\t\t\tComment(%q)", name, annotation, computedComment(apiPath, name))
	case name == "ix_id":
		return fmt.Sprintf("field.Int(%q).\n\t\t\tOptional().\n\t\t\tComment(%q)", name, "Internet exchange ID (computed)")
	case strings.HasSuffix(name, "_request"):
		return fmt.Sprintf("field.String(%q).\n\t\t\tOptional().\n\t\t\tNillable().\n\t\t\tComment(%q)", name, computedComment(apiPath, name))
	case strings.HasSuffix(name, "_status"):
		return fmt.Sprintf("field.String(%q).\n\t\t\tOptional().\n\t\t\tDefault(\"\").\n\t\t\tComment(%q)", name, computedComment(apiPath, name))
	default:
		return fmt.Sprintf("field.String(%q).\n\t\t\tOptional().\n\t\t\tComment(%q)", name, computedComment(apiPath, name))
	}
}

type namedRelationship struct {
	name string
	rel  Relationship
}

func sortedRelationships(rels map[string]Relationship) []namedRelationship {
	var result []namedRelationship
	for name, rel := range rels {
		result = append(result, namedRelationship{name, rel})
	}
	slices.SortFunc(result, func(a, b namedRelationship) int {
		return cmp.Compare(a.name, b.name)
	})
	return result
}

// rowGatedEdgeTargets is the set of API paths whose rows the ent privacy
// policy hides by tier. Only poc has a row-level gate (poc.visible).
//
// A GraphQL where-input predicate over an edge to such a type
// (hasPocs, hasPocsWith) runs as a plain SQL neighbor query. The privacy
// policy of the target does not apply to it, so a caller can filter
// parents on the contact data of hidden rows and use the match or no
// match as a boolean oracle. Edges that point to these types thus get no
// where-input predicates. The edge stays in the output type, where the
// policy filters the rows.
var rowGatedEdgeTargets = map[string]bool{
	"poc": true,
}

// generateEdgeCode produces entgo edge definition code for a relationship.
func generateEdgeCode(name string, rel Relationship, ot ObjectType, schema *Schema) string {
	targetType := apiPathToModelName(rel.Target, schema)
	if targetType == "" {
		return ""
	}

	eagerLoad := ".\n\t\t\tAnnotations(entrest.WithEagerLoad(true))"

	switch rel.Type {
	case "many_to_one":
		// This type has a FK to the target: edge.From
		refName := inferEdgeRefName(ot.APIPath, rel.Target, schema)
		return fmt.Sprintf("edge.From(%q, %s.Type).\n\t\t\tRef(%q).\n\t\t\tField(%q).\n\t\t\tUnique()%s",
			name, targetType, refName, rel.Field, eagerLoad)

	case "one_to_many":
		// This type owns the reverse edge: edge.To
		annotations := eagerLoad
		if rowGatedEdgeTargets[rel.Target] {
			annotations = ".\n\t\t\tAnnotations(\n\t\t\t\tentrest.WithEagerLoad(true),\n\t\t\t\tentgql.Skip(entgql.SkipWhereInput),\n\t\t\t)"
		}
		return fmt.Sprintf("edge.To(%q, %s.Type)%s",
			name, targetType, annotations)
	}
	return ""
}

// apiPathToModelName converts an API path to its entgo model type name.
func apiPathToModelName(apiPath string, schema *Schema) string {
	if ot, ok := schema.ObjectTypes[apiPath]; ok {
		return ot.ModelName
	}
	return ""
}

// inferEdgeRefName determines the edge reference name (the corresponding
// edge.To name on the target type).
func inferEdgeRefName(sourceAPI, targetAPI string, schema *Schema) string {
	targetOT, ok := schema.ObjectTypes[targetAPI]
	if !ok {
		return sourceAPI + "s"
	}

	// Find the relationship on the target that points back to the source.
	for relName, rel := range targetOT.Relationships {
		if rel.Type == "one_to_many" && rel.Target == sourceAPI {
			return relName
		}
	}

	return simplePlural(toSnakeCase(apiPathToModelName(sourceAPI, schema)))
}

// generateIndexes produces index field lists for common query patterns.
func generateIndexes(apiPath string, ot ObjectType) []string {
	var indexes []string

	// Always index name and status if they exist.
	if _, ok := ot.Fields["name"]; ok {
		indexes = append(indexes, "name")
	}

	// Index FK fields.
	for name, fd := range ot.Fields {
		if fd.References != "" {
			indexes = append(indexes, name)
		}
	}

	// Index special fields.
	switch apiPath {
	case "net":
		indexes = append(indexes, "asn")
	case "ixpfx":
		indexes = append(indexes, "prefix")
	case "poc":
		indexes = append(indexes, "role")
	}

	// Always index status (common field).
	indexes = append(indexes, "status")

	// Always index updated (supports (-updated, -id) ORDER BY index scan
	// for default list ordering across all 13 entities).
	indexes = append(indexes, "updated")

	slices.Sort(indexes)
	// Deduplicate.
	result := indexes[:0]
	seen := make(map[string]bool)
	for _, idx := range indexes {
		if !seen[idx] {
			seen[idx] = true
			result = append(result, idx)
		}
	}
	return result
}

// ExpectedIndexesFor returns the canonical expected index set for a given
// entity, derived purely from its schema declaration. It exists as the
// test-side mirror of generateIndexes so TestGenerateIndexes can assert
// equality against schema/peeringdb.json without maintaining a hand-rolled
// allow-list. Any divergence between this function and generateIndexes is
// itself a bug -- they must encode the same rules.
//
// The implementation is intentionally a thin wrapper around generateIndexes
// rather than a parallel re-implementation. The test's value comes from
// running this against the *full* schema and asserting structural sanity
// (every emitted index refers to an actual field, an always-on synthetic,
// or a documented apiPath special-case) rather than from re-deriving the
// same rules in two places that could themselves drift. See
// the project history for the rationale.
func ExpectedIndexesFor(apiPath string, ot ObjectType) []string {
	return generateIndexes(apiPath, ot)
}

// hasFieldType reports whether any object type declares a field of the
// given schema type.
func hasFieldType(schema *Schema, fieldType string) bool {
	for _, ot := range schema.ObjectTypes {
		for _, fd := range ot.Fields {
			if fd.Type == fieldType {
				return true
			}
		}
	}
	return false
}

// jsonObjectSchemaSrc is the OpenAPI schema helper for json_object fields.
// generateTypesFile emits it only when a field uses it, because an unused
// function in ent/schema fails the lint gate.
const jsonObjectSchemaSrc = `
// jsonObjectSchema returns the OpenAPI schema for an opaque JSON object
// field. The key set is open, so any property is allowed.
func jsonObjectSchema() *ogen.Schema {
	s := ogen.NewSchema().SetType("object")
	s.AdditionalProperties = &ogen.AdditionalProperties{Bool: new(true)}
	return s
}
`

// generateTypesFile produces the shared types.go file. withObjectSchema
// adds the jsonObjectSchema helper that json_object fields reference.
func generateTypesFile(withObjectSchema bool) ([]byte, error) {
	src := `// Package schema defines the entgo schema types for PeeringDB objects.
package schema

import "github.com/ogen-go/ogen"

// The SocialMedia value type moved to ent/schematypes to
// break an import cycle introduced when poc.go's Policy() started
// importing ent/poc for generated where-predicates. See
// ent/schematypes/schematypes.go for the full rationale.

// socialMediaSchema returns the OpenAPI schema for the social_media JSON field.
// Required because entrest cannot auto-infer the schema for custom struct types.
func socialMediaSchema() *ogen.Schema {
	return ogen.NewSchema().SetType("array").SetItems(
		ogen.NewSchema().SetType("object").
			AddRequiredProperties(
				ogen.String().ToProperty("service"),
				ogen.String().ToProperty("identifier"),
			),
	)
}
`
	if withObjectSchema {
		src += jsonObjectSchemaSrc
	}
	return format.Source([]byte(src))
}

// schemaTemplate is the Go text template for entgo schema files.
var schemaTemplate = `package schema

import (
	"entgo.io/contrib/entgql"
	"entgo.io/ent"
	"entgo.io/ent/schema"
	{{- if .HasEdges}}
	"entgo.io/ent/schema/edge"
	{{- end}}
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/lrstanley/entrest"
	{{- if .HasSocialMedia}}

	"github.com/dotwaffle/peeringdb-plus/ent/schematypes"
	{{- end}}
)

// {{.ModelName}} holds the schema definition for the {{.ModelName}} entity.
// Maps to the PeeringDB "{{.APIPath}}" object type.
type {{.ModelName}} struct {
	ent.Schema
}

// Fields of the {{.ModelName}}.
func ({{.ModelName}}) Fields() []ent.Field {
	return []ent.Field{
		field.Int("id").
			Positive().
			Immutable().
			Comment("PeeringDB {{toLower .ModelName}} ID"),
		{{- range .Fields}}
		{{.Code}},
		{{- end}}
		{{- if .ComputedFields}}

		// Computed fields (from serializer)
		{{- range .ComputedFields}}
		{{.Code}},
		{{- end}}
		{{- end}}

		// HandleRefModel common fields
		field.Time("created").
			Immutable().
			Annotations(entrest.WithFilter(entrest.FilterGT | entrest.FilterGTE | entrest.FilterLT | entrest.FilterLTE)).
			Comment("PeeringDB creation timestamp"),
		field.Time("updated").
			Annotations(
				entrest.WithFilter(entrest.FilterGT|entrest.FilterGTE|entrest.FilterLT|entrest.FilterLTE),
				entrest.WithSortable(true),
			).
			Comment("PeeringDB last update timestamp"),
		field.String("status").
			Default("ok").
			Annotations(entrest.WithFilter(entrest.FilterGroupEqual | entrest.FilterGroupArray)).
			Comment({{printf "%q" .StatusComment}}),
	}
}

// Edges of the {{.ModelName}}.
func ({{.ModelName}}) Edges() []ent.Edge {
	{{- if .HasEdges}}
	return []ent.Edge{
		{{- range .Edges}}
		{{.Code}},
		{{- end}}
	}
	{{- else}}
	return nil
	{{- end}}
}

// Indexes of the {{.ModelName}}.
func ({{.ModelName}}) Indexes() []ent.Index {
	return []ent.Index{
		{{- range .Indexes}}
		index.Fields("{{.}}"),
		{{- end}}
		{{- if eq .APIPath "netixlan"}}
		// Exact address lookup for the MCP lookup_ip tool.
		index.Fields("ipaddr4"),
		index.Fields("ipaddr6"),
		{{- end}}
		{{- if eq .APIPath "ixpfx"}}
		// Protocol-bounded prefix scans for the MCP lookup_ip tool.
		index.Fields("status", "protocol"),
		{{- end}}
		// Composite (status, updated, created, id) index. The pdbcompat
		// ?since= COUNT(*) reads it as a covering index for the status set
		// plus the updated bound (verified with EXPLAIN QUERY PLAN).
		// entrest and ConnectRPC list and stream queries order by
		// (-updated, -created, -id). SQLite reads that order from this
		// index without a temp B-tree only when the client filters on one
		// status. Their default lists have no status filter: they do not
		// use this index and sort in a temp B-tree. A leading status
		// column is required for the filtered case: the planner ignores a
		// bare updated, created, id index, reads the single-column status
		// index for the filter and then sorts. pdbcompat lists do not use
		// this index: they are ordered by id, or by updated for a ?since=
		// window.
		index.Fields("status", "updated", "created", "id"),
	}
}

// Annotations of the {{.ModelName}}.
func ({{.ModelName}}) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entgql.RelayConnection(),
		entgql.QueryField(),
		entrest.WithIncludeOperations(entrest.OperationRead, entrest.OperationList),
		entrest.WithDefaultSort("updated"),
		entrest.WithDefaultOrder(entrest.OrderDesc),
	}
}

// Hooks returns {{.ModelName}} mutation hooks. Removed 2026-04-28
// (post v1.18.5): the prior otelMutationHook created one OTel span per
// mutation, which exploded the parent sync trace to >7.5MB during
// large catch-up cycles (270k upserts → 270k child spans → Tempo
// rejected the trace with TRACE_TOO_LARGE). Per-type and per-cycle
// observability is already covered by:
//   - pdbplus.sync.type.objects counter (per-type cumulative)
//   - pdbplus.sync.duration histogram (per-cycle)
//   - sync-fetch-{type} / sync-upsert-{type} per-step spans
// Restore on a per-Op basis only if a specific debugging need surfaces.
func ({{.ModelName}}) Hooks() []ent.Hook {
	return nil
}
`

// toSnakeCase converts CamelCase to snake_case.
func toSnakeCase(s string) string {
	var result []rune
	for i, r := range s {
		if unicode.IsUpper(r) {
			if i > 0 {
				prev := rune(s[i-1])
				if unicode.IsLower(prev) || (i+1 < len(s) && unicode.IsLower(rune(s[i+1]))) {
					result = append(result, '_')
				}
			}
			result = append(result, unicode.ToLower(r))
		} else {
			result = append(result, r)
		}
	}
	return string(result)
}

// toTitleCase converts snake_case to Title Case.
func toTitleCase(s string) string {
	words := strings.Split(s, "_")
	for i, w := range words {
		if len(w) > 0 {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

// sortedFieldNames returns field names sorted alphabetically, but with FK fields
// (those with References) sorted first.
func sortedFieldNames(fields map[string]FieldDef) []string {
	var fks, regular []string
	for name, fd := range fields {
		if fd.References != "" {
			fks = append(fks, name)
		} else {
			regular = append(regular, name)
		}
	}
	slices.Sort(fks)
	slices.Sort(regular)
	return append(fks, regular...)
}

// isNameField returns true if the field is a "name" type field that should have NotEmpty.
func isNameField(name string) bool {
	return name == "name" || name == "prefix" || name == "role"
}

// isTombstoneVulnerableField returns true if the field is structurally
// likely to arrive empty on upstream PeeringDB tombstones (the GDPR-style
// PII-scrub pattern empirically confirmed for ?since= responses on
// 2026-04-26). NotEmpty() validators on these fields
// would reject incoming tombstones at the upsert builder, aborting
// incremental sync cycles.
//
// Drops:
//   - "name" -- added 2026-04-26 after the
//     live spike confirmed name="" tombstones for the 6 folded
//     entities (org, network, facility, ix, carrier, campus).
//   - "role" -- added in v1.18.0.
//     poc.role is the next obvious PII-scrub target on the same poc rows
//     that already shipped tombstones in the spike; surfacing now
//     prevents the next "incremental sync silently aborted on first
//     poc tombstone" incident.
//   - "prefix": added 2026-09-25. Upstream ixpfx tombstone 4185
//     (deleted 2024-09-10) has "prefix": null, which decodes to "". The
//     history sweep fetched it, and every cycle that fetched its window
//     failed at the upsert. The mirror stores "" and /api renders it as
//     null.
func isTombstoneVulnerableField(name string) bool {
	return name == "name" || name == "role" || name == "prefix"
}
