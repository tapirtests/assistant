package generation

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tapirtests/core/format"
	"github.com/tapirtests/core/model"
)

const maxSwaggerSize = 4 << 20

// ReadSwagger reads the current project's local Swagger source within dir.
// A URL, an absolute path, and a symlink outside dir cannot be opened.
func ReadSwagger(dir string, project []byte) ([]byte, error) {
	var metadata struct {
		Spec model.SpecRef `json:"spec"`
	}
	if err := json.Unmarshal(project, &metadata); err != nil {
		return nil, err
	}
	source := metadata.Spec.Source
	if metadata.Spec.Type != "swagger2" || source == "" {
		return nil, nil
	}
	if !filepath.IsLocal(source) || strings.ContainsAny(source, ":\\") {
		return nil, errors.New("Swagger source must be a relative project path")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Stat(source)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxSwaggerSize {
		return nil, errors.New("Swagger source must be a regular file within the size limit")
	}
	file, err := root.Open(source)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("Swagger source must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxSwaggerSize+1))
	if len(data) > maxSwaggerSize {
		return nil, errors.New("Swagger source exceeds the size limit")
	}
	return data, err
}

type swaggerObject = map[string]any

type swaggerOperation struct {
	id, method, path string
	item, operation  swaggerObject
}

var swaggerMethods = []string{"get", "head", "post", "put", "patch", "delete", "options"}

// importSwaggerOperation stages a single missing operation in a private snapshot.
// The caller only publishes this snapshot as part of a validated scenario edit.
func importSwaggerOperation(base Pair, project *model.Project, source []byte, target string) (Pair, *model.Project, string) {
	if len(source) == 0 || len(source) > maxSwaggerSize || !json.Valid(source) {
		return base, project, ""
	}
	spec, err := obj(source)
	if err != nil || spec["swagger"] != "2.0" {
		return base, project, ""
	}
	selected, ok := selectSwaggerOperation(spec, target)
	if !ok || project.Requests[model.RequestID(selected.id)] != nil {
		return base, project, ""
	}
	doc, err := obj(base.Project)
	if err != nil {
		return base, project, ""
	}
	request, err := selected.request(spec, doc, project)
	if err != nil {
		return base, project, ""
	}
	budget := maxSwaggerSize
	if !withinSwaggerBudget(request, &budget, 0) {
		return base, project, ""
	}
	objectAt(doc, "requests")[selected.id] = request
	staged, err := marshalWithLayout(base.Project, doc)
	if err != nil {
		return base, project, ""
	}
	decoded, diagnostics := format.Decode(staged, "tapir.json")
	if diagnostics.HasErrors() {
		return base, project, ""
	}
	base.Project = staged
	return base, decoded, selected.id
}

func selectSwaggerOperation(spec swaggerObject, target string) (swaggerOperation, bool) {
	paths, _ := spec["paths"].(swaggerObject)
	var matches []swaggerOperation
	idCounts := map[string]int{}
	for path, value := range paths {
		item, _ := value.(swaggerObject)
		if item["$ref"] != nil || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#") {
			continue
		}
		for _, method := range swaggerMethods {
			op, ok := item[method].(swaggerObject)
			if !ok {
				continue
			}
			method = strings.ToUpper(method)
			id, _ := op["operationId"].(string)
			if id == "" {
				id = method + " " + path
			}
			idCounts[id]++
			if id == target || method+" "+path == target {
				matches = append(matches, swaggerOperation{id, method, path, item, op})
			}
		}
	}
	if len(matches) != 1 || idCounts[matches[0].id] != 1 {
		return swaggerOperation{}, false
	}
	return matches[0], true
}

func (selected swaggerOperation) request(spec, doc swaggerObject, project *model.Project) (swaggerObject, error) {
	op := swaggerObject{"protocol": "http", "method": selected.method, "path": selected.path}
	schemaNodes := 0
	inputs, err := selected.inputs(spec, op, &schemaNodes)
	if err != nil {
		return nil, err
	}
	auth, err := selected.authInputs(spec, doc, project)
	if err != nil {
		return nil, err
	}
	inputs = append(inputs, auth...)

	rawResponses, ok := selected.operation["responses"].(swaggerObject)
	if !ok || len(rawResponses) == 0 {
		return nil, errors.New("Swagger operation requires a response contract")
	}
	responses := make(swaggerObject, len(rawResponses))
	for status, raw := range rawResponses {
		response, err := resolveSwaggerRef(spec, raw, "responses")
		if err != nil {
			return nil, err
		}
		result := swaggerObject{"description": response["description"]}
		if schema, exists := response["schema"]; exists {
			if result["schema"], err = expandSwaggerSchema(spec, schema, &schemaNodes); err != nil {
				return nil, err
			}
		}
		responses[status] = result
	}
	description, _ := selected.operation["description"].(string)
	summary, _ := selected.operation["summary"].(string)
	if summary != "" && summary != description {
		description = strings.TrimSpace(summary + "\n" + description)
	}
	return swaggerObject{"operation": op, "inputs": inputs, "responses": responses, "description": description}, nil
}

func (selected swaggerOperation) inputs(spec, operation swaggerObject, schemaNodes *int) ([]swaggerObject, error) {
	// Operation parameters override path parameters with the same name and location.
	var inputs []swaggerObject
	positions := map[string]int{}
	for _, scope := range []swaggerObject{selected.item, selected.operation} {
		raw, ok := scope["parameters"].([]any)
		if !ok && scope["parameters"] != nil {
			return nil, errors.New("invalid Swagger parameters")
		}
		seen := map[string]bool{}
		for _, value := range raw {
			param, err := resolveSwaggerRef(spec, value, "parameters")
			if err != nil {
				return nil, err
			}
			name, _ := param["name"].(string)
			in, _ := param["in"].(string)
			key := in + "." + name
			if name == "" || seen[key] {
				return nil, errors.New("invalid or duplicate Swagger parameter")
			}
			seen[key] = true
			input, err := swaggerInput(spec, param, key, in, schemaNodes)
			if err != nil {
				return nil, err
			}
			if i, ok := positions[key]; ok {
				inputs[i] = input
			} else {
				positions[key] = len(inputs)
				inputs = append(inputs, input)
			}
		}
	}
	bodySeen := false
	for _, input := range inputs {
		if input["name"] != "body" {
			continue
		}
		if bodySeen {
			return nil, errors.New("multiple Swagger body parameters")
		}
		bodySeen = true
		consumes, err := selected.jsonConsumes(spec)
		if err != nil {
			return nil, err
		}
		operation["consumes"] = consumes
	}
	return inputs, nil
}

var parameterSchemaKeys = []string{"type", "format", "items", "default", "example", "enum", "maximum", "exclusiveMaximum",
	"minimum", "exclusiveMinimum", "maxLength", "minLength", "pattern", "maxItems", "minItems", "uniqueItems", "multipleOf"}

func swaggerInput(spec, param swaggerObject, key, in string, schemaNodes *int) (swaggerObject, error) {
	var schema any
	switch in {
	case "body":
		key, schema = "body", param["schema"]
	case "path", "query", "header":
		switch param["type"] {
		case "array":
			if in != "query" || param["collectionFormat"] != "multi" {
				return nil, errors.New("unsupported Swagger array serialization")
			}
		case "string", "boolean", "integer", "number":
		default:
			return nil, errors.New("unsupported Swagger scalar type")
		}
		fields := swaggerObject{}
		for _, name := range parameterSchemaKeys {
			if value, ok := param[name]; ok {
				fields[name] = value
			}
		}
		schema = fields
	default:
		return nil, errors.New("unsupported Swagger parameter location")
	}
	expanded, err := expandSwaggerSchema(spec, schema, schemaNodes)
	if err != nil {
		return nil, err
	}
	required, _ := param["required"].(bool)
	description, _ := param["description"].(string)
	return swaggerObject{"name": key, "required": required, "description": description, "schema": expanded}, nil
}

func (selected swaggerOperation) jsonConsumes(spec swaggerObject) (string, error) {
	raw, exists := selected.operation["consumes"]
	if !exists {
		raw = spec["consumes"]
	}
	if raw == nil {
		return "application/json", nil
	}
	contentTypes, ok := raw.([]any)
	if !ok {
		return "", errors.New("invalid Swagger consumes")
	}
	var candidates []string
	for _, value := range contentTypes {
		text, ok := value.(string)
		if !ok {
			continue
		}
		mediaType, _, err := mime.ParseMediaType(text)
		if err != nil {
			continue
		}
		if mediaType == "application/json" {
			return text, nil
		}
		if strings.HasSuffix(mediaType, "+json") {
			candidates = append(candidates, text)
		}
	}
	if len(candidates) == 1 {
		return candidates[0], nil
	}
	return "", errors.New("Swagger operation has no unambiguous supported JSON content type")
}

func (selected swaggerOperation) authInputs(spec, doc swaggerObject, project *model.Project) ([]swaggerObject, error) {
	raw, exists := selected.operation["security"]
	if !exists {
		raw = spec["security"]
	}
	if raw == nil {
		return nil, nil
	}
	alternatives, ok := raw.([]any)
	if !ok {
		return nil, errors.New("invalid Swagger security")
	}
	var requirement swaggerObject
	optional := false
	for _, alt := range alternatives {
		method, ok := alt.(swaggerObject)
		if !ok {
			return nil, errors.New("invalid Swagger security alternative")
		}
		if len(method) == 0 {
			optional = true
			continue
		}
		if requirement != nil {
			return nil, errors.New("Tapir v1 cannot represent alternative auth schemes")
		}
		requirement = method
	}
	var ids []string
	for id := range requirement {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var inputs []swaggerObject
	schemes, _ := spec["securityDefinitions"].(swaggerObject)
	for _, id := range ids {
		scopes, ok := requirement[id].([]any)
		scheme, _ := schemes[id].(swaggerObject)
		in, _ := scheme["in"].(string)
		name, _ := scheme["name"].(string)
		if !ok || len(scopes) != 0 || scheme["type"] != "apiKey" || name == "" || (in != "header" && in != "query") {
			return nil, errors.New("unsupported Swagger security scheme")
		}
		if existing := project.SecuritySchemes[id]; existing != nil {
			sameName := existing.ParamName == name || in == "header" && strings.EqualFold(existing.ParamName, name)
			if existing.Type != model.SecurityAPIKey || string(existing.In) != in || !sameName {
				return nil, errors.New("Swagger security definition conflicts with Tapir project")
			}
		} else {
			objectAt(doc, "securitySchemes")[id] = swaggerObject{"type": "apiKey", "in": in, "paramName": name}
		}
		input := swaggerObject{"name": "auth." + id, "required": !optional, "schema": swaggerObject{"type": "string"}}
		if description, ok := scheme["description"].(string); ok {
			input["description"] = description
		}
		inputs = append(inputs, input)
	}
	return inputs, nil
}

func objectAt(doc swaggerObject, key string) swaggerObject {
	value, _ := doc[key].(swaggerObject)
	if value == nil {
		value = swaggerObject{}
		doc[key] = value
	}
	return value
}

func resolveSwaggerRef(spec swaggerObject, raw any, section string) (swaggerObject, error) {
	seen := map[string]bool{}
	for {
		value, ok := raw.(swaggerObject)
		if !ok {
			return nil, errors.New("invalid Swagger object or reference")
		}
		ref, hasRef := value["$ref"]
		if !hasRef {
			return value, nil
		}
		text, ok := ref.(string)
		name, local := strings.CutPrefix(text, "#/"+section+"/")
		if !ok || !local || name == "" || strings.Contains(name, "/") || seen[text] || len(seen) >= 32 {
			return nil, errors.New("unsupported or cyclic Swagger reference")
		}
		name = strings.NewReplacer("~1", "/", "~0", "~").Replace(name)
		dict, _ := spec[section].(swaggerObject)
		seen[text] = true
		raw = dict[name]
	}
}

func expandSwaggerSchema(spec swaggerObject, raw any, nodes *int) (swaggerObject, error) {
	var expand func(any, int) (swaggerObject, error)
	expand = func(raw any, depth int) (swaggerObject, error) {
		(*nodes)++
		if depth == 32 || *nodes > 2048 {
			return nil, errors.New("Swagger schema is recursive or exceeds expansion limits")
		}
		schema, err := resolveSwaggerRef(spec, raw, "definitions")
		if err != nil {
			return nil, err
		}
		out := make(swaggerObject, len(schema))
		for key, child := range schema {
			switch key {
			case "items":
				child, err = expand(child, depth+1)
			case "additionalProperties":
				if _, isBool := child.(bool); !isBool {
					child, err = expand(child, depth+1)
				}
			case "properties":
				input, ok := child.(swaggerObject)
				if !ok {
					return nil, errors.New("invalid Swagger schema properties")
				}
				output := make(swaggerObject, len(input))
				for name, property := range input {
					expanded, err := expand(property, depth+1)
					if err != nil {
						return nil, err
					}
					output[name] = expanded
				}
				child = output
			case "allOf":
				input, ok := child.([]any)
				if !ok {
					return nil, errors.New("invalid Swagger allOf")
				}
				output := make([]swaggerObject, len(input))
				for i, entry := range input {
					output[i], err = expand(entry, depth+1)
					if err != nil {
						return nil, err
					}
				}
				child = output
			}
			if err != nil {
				return nil, err
			}
			out[key] = child
		}
		return out, nil
	}
	return expand(raw, 0)
}

// Expanded references can repeat large examples or descriptions. Limit the
// expansion before marshaling and sending the staged project to the model.
func withinSwaggerBudget(value any, remaining *int, depth int) bool {
	*remaining -= 16
	if *remaining < 0 || depth > 64 {
		return false
	}
	switch value := value.(type) {
	case string:
		*remaining -= len(value)
	case json.Number:
		*remaining -= len(value)
	case swaggerObject:
		for key, child := range value {
			*remaining -= len(key)
			if !withinSwaggerBudget(child, remaining, depth+1) {
				return false
			}
		}
	case []swaggerObject:
		for _, child := range value {
			if !withinSwaggerBudget(child, remaining, depth+1) {
				return false
			}
		}
	case []any:
		for _, child := range value {
			if !withinSwaggerBudget(child, remaining, depth+1) {
				return false
			}
		}
	}
	return *remaining >= 0
}
