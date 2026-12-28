// Package apicontract checks docs/openapi.yaml against what the handlers
// really do, in two ways:
//
//   - Analyze reads the handlers' code (with type information) and finds, for
//     every route, the path, query and header parameters it reads, the type
//     it decodes the body into, the status codes it writes and the type of
//     each body. Compare then checks them against the spec in both
//     directions: a field or parameter the handler uses that the spec
//     doesn't name fails, and so does one the spec names that the handler
//     never reads or writes.
//   - Middleware checks real requests and responses against the spec in
//     tests that run the router on a database.
//
// Go's JSON decoding ignores fields it doesn't know, so checking responses
// alone would let a request field with the wrong name pass. The static half
// is what catches that.
package apicontract

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Spec is an OpenAPI 3.1 document, read as far as the checks need.
type Spec struct {
	doc map[string]any
}

// LoadSpec parses an OpenAPI document.
func LoadSpec(data []byte) (*Spec, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse spec: %w", err)
	}
	return &Spec{doc: doc}, nil
}

// Operation is one method and path template, e.g. "GET /api/v1/employees".
type Operation struct {
	Method string
	Path   string
	op     map[string]any
	params []map[string]any
}

func (o Operation) String() string { return o.Method + " " + o.Path }

// Operations lists every operation in the spec, sorted.
func (s *Spec) Operations() []Operation {
	var ops []Operation
	for p, v := range mapOf(s.doc["paths"]) {
		item := mapOf(v)
		common := listOf(item["parameters"])
		for m, ov := range item {
			method := strings.ToUpper(m)
			if !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"}, method) {
				continue
			}
			op := mapOf(ov)
			var params []map[string]any
			for _, pv := range append(append([]any{}, common...), listOf(op["parameters"])...) {
				if pm, ok := s.resolve(pv).(map[string]any); ok {
					params = append(params, pm)
				}
			}
			ops = append(ops, Operation{Method: method, Path: p, op: op, params: params})
		}
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].String() < ops[j].String() })
	return ops
}

// Operation returns the operation of a method and path template.
func (s *Spec) Operation(method, path string) (Operation, bool) {
	for _, op := range s.Operations() {
		if op.Method == method && op.Path == path {
			return op, true
		}
	}
	return Operation{}, false
}

// Match finds the operation of a request. Literal path segments win over
// templated ones, so /salary/snapshots/1 isn't /salary/{month}/{employeeID}.
func (s *Spec) Match(method, path string) (Operation, map[string]string, bool) {
	segs := strings.Split(strings.Trim(path, "/"), "/")
	var best Operation
	var bestVars map[string]string
	bestLiterals, found := -1, false
	for _, op := range s.Operations() {
		if op.Method != method {
			continue
		}
		tsegs := strings.Split(strings.Trim(op.Path, "/"), "/")
		if len(tsegs) != len(segs) {
			continue
		}
		vars, literals, ok := map[string]string{}, 0, true
		for i, t := range tsegs {
			if strings.HasPrefix(t, "{") && strings.HasSuffix(t, "}") {
				v, _ := url.PathUnescape(segs[i])
				vars[strings.Trim(t, "{}")] = v
			} else if t == segs[i] {
				literals++
			} else {
				ok = false
				break
			}
		}
		if ok && literals > bestLiterals {
			best, bestVars, bestLiterals, found = op, vars, literals, true
		}
	}
	return best, bestVars, found
}

// Params returns the operation's parameters in one place ("path", "query"
// or "header"), by name, with whether each is required.
func (o Operation) Params(in string) map[string]bool {
	out := map[string]bool{}
	for _, p := range o.params {
		if p["in"] == in {
			name, _ := p["name"].(string)
			required, _ := p["required"].(bool)
			out[name] = required
		}
	}
	return out
}

// RequestBody returns the schema of the operation's JSON request body, and
// whether it has a body at all (of any media type).
func (s *Spec) RequestBody(o Operation) (schema any, hasBody bool) {
	rb, ok := s.resolve(o.op["requestBody"]).(map[string]any)
	if !ok {
		return nil, false
	}
	media, ok := mapOf(rb["content"])["application/json"].(map[string]any)
	if !ok {
		return nil, true
	}
	return media["schema"], true
}

// Response is one documented response of an operation.
type Response struct {
	Status  string
	JSON    any      // schema of the JSON body; nil when it isn't JSON
	Media   []string // media types of the body; empty when it has none
	Headers []string
	// Required are the headers always sent (required: true).
	Required []string
}

// Responses lists the operation's documented responses, by status.
func (s *Spec) Responses(o Operation) map[string]Response {
	out := map[string]Response{}
	for code, rv := range mapOf(o.op["responses"]) {
		r := mapOf(s.resolve(rv))
		resp := Response{Status: code}
		for media, mv := range mapOf(r["content"]) {
			resp.Media = append(resp.Media, media)
			if media == "application/json" {
				resp.JSON = mapOf(mv)["schema"]
			}
		}
		for h, hv := range mapOf(r["headers"]) {
			resp.Headers = append(resp.Headers, h)
			if req, _ := mapOf(s.resolve(hv))["required"].(bool); req {
				resp.Required = append(resp.Required, h)
			}
		}
		sort.Strings(resp.Required)
		sort.Strings(resp.Media)
		sort.Strings(resp.Headers)
		out[code] = resp
	}
	return out
}

// CheckRequest checks a request's parameters against its operation: every
// query parameter is declared, required ones are present, and values fit
// their schemas.
func (s *Spec) CheckRequest(op Operation, pathVars map[string]string, query url.Values, header http.Header) []string {
	var errs []string
	declared := map[string]bool{}
	for _, p := range op.params {
		name, _ := p["name"].(string)
		in, _ := p["in"].(string)
		required, _ := p["required"].(bool)
		schema, _ := s.resolve(p["schema"]).(map[string]any)
		var values []string
		switch in {
		case "query":
			declared[name] = true
			values = query[name]
		case "path":
			if v, ok := pathVars[name]; ok {
				values = []string{v}
			}
		case "header":
			if v := header.Get(name); v != "" {
				values = []string{v}
			}
		default:
			continue
		}
		if required && len(values) == 0 {
			errs = append(errs, fmt.Sprintf("%s: required %s parameter %q missing", op, in, name))
		}
		for _, v := range values {
			if err := s.checkParam(schema, v); err != "" {
				errs = append(errs, fmt.Sprintf("%s: %s parameter %q=%q: %s", op, in, name, v, err))
			}
		}
	}
	for name := range query {
		if !declared[name] {
			errs = append(errs, fmt.Sprintf("%s: query parameter %q isn't in the spec", op, name))
		}
	}
	return errs
}

func (s *Spec) checkParam(schema map[string]any, v string) string {
	if schema == nil {
		return ""
	}
	if typeOf(schema) == "array" {
		items, _ := s.resolve(schema["items"]).(map[string]any)
		return s.checkParam(items, v)
	}
	var value any = v
	switch typeOf(schema) {
	case "integer", "number":
		var f float64
		if err := json.Unmarshal([]byte(v), &f); err != nil {
			return "not a number"
		}
		value = f
	case "boolean":
		if v != "true" && v != "false" {
			return "not a boolean"
		}
		value = v == "true"
	}
	if errs := s.check(value, schema, "", true); len(errs) > 0 {
		return errs[0]
	}
	return ""
}

// CheckRequestBody checks a JSON request body against the operation's
// request schema, with no field the spec doesn't declare.
func (s *Spec) CheckRequestBody(op Operation, body []byte) []string {
	schema, has := s.RequestBody(op)
	if !has {
		if len(strings.TrimSpace(string(body))) > 0 {
			return []string{fmt.Sprintf("%s: sent a body, but the spec has none", op)}
		}
		return nil
	}
	if schema == nil {
		return nil
	}
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		return []string{fmt.Sprintf("%s: request body isn't JSON: %v", op, err)}
	}
	return prefix(op.String()+" request: ", s.check(value, schema, "$", true))
}

// CheckResponse checks a response against the operation: the status is
// documented, a JSON body fits its schema with no undeclared field, and the
// headers the spec marks required are sent.
func (s *Spec) CheckResponse(op Operation, status int, header http.Header, body []byte) []string {
	resp, ok := s.Responses(op)[fmt.Sprint(status)]
	if !ok {
		return []string{fmt.Sprintf("%s: no %d response in the spec", op, status)}
	}
	var errs []string
	for _, h := range resp.Required {
		if header.Get(h) == "" {
			errs = append(errs, fmt.Sprintf("%s: %d response has no %s header", op, status, h))
		}
	}
	ct, _, _ := strings.Cut(header.Get("Content-Type"), ";")
	switch {
	case resp.JSON != nil:
		if ct != "application/json" {
			return append(errs, fmt.Sprintf("%s: %d response is %q, the spec says JSON", op, status, ct))
		}
		var value any
		if err := json.Unmarshal(body, &value); err != nil {
			return append(errs, fmt.Sprintf("%s: body isn't JSON: %v", op, err))
		}
		errs = append(errs, prefix(fmt.Sprintf("%s %d: ", op, status), s.check(value, resp.JSON, "$", true))...)
	case len(resp.Media) == 0:
		if len(body) > 0 {
			errs = append(errs, fmt.Sprintf("%s: %d response has a body, the spec has none", op, status))
		}
	default:
		if !slices.Contains(resp.Media, ct) {
			errs = append(errs, fmt.Sprintf("%s: %d response is %q, the spec says %v", op, status, ct, resp.Media))
		}
	}
	return errs
}

func prefix(p string, errs []string) []string {
	for i := range errs {
		errs[i] = p + errs[i]
	}
	return errs
}

func (s *Spec) resolve(v any) any {
	for range 20 {
		m, ok := v.(map[string]any)
		if !ok {
			return v
		}
		ref, ok := m["$ref"].(string)
		if !ok {
			return v
		}
		var cur any = s.doc
		for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			cur = mapOf(cur)[strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")]
		}
		v = cur
	}
	return v
}

// types is the schema's types; "null" included when it is nullable.
func (s *Spec) types(schema map[string]any) []string {
	var ts []string
	switch t := schema["type"].(type) {
	case string:
		ts = []string{t}
	case []any:
		for _, x := range t {
			if xs, ok := x.(string); ok {
				ts = append(ts, xs)
			}
		}
	}
	if n, _ := schema["nullable"].(bool); n {
		ts = append(ts, "null")
	}
	return ts
}

func typeOf(schema map[string]any) string {
	switch t := schema["type"].(type) {
	case string:
		return t
	case []any:
		for _, x := range t {
			if xs, ok := x.(string); ok && xs != "null" {
				return xs
			}
		}
	}
	return ""
}

// objectShape flattens allOf: the properties and required fields of the
// schema and all its allOf parts, and whether other keys are allowed.
func (s *Spec) objectShape(schema map[string]any) (props map[string]any, required []string, open bool) {
	props = map[string]any{}
	var walk func(map[string]any)
	walk = func(sc map[string]any) {
		for k, v := range mapOf(sc["properties"]) {
			props[k] = v
		}
		for _, r := range listOf(sc["required"]) {
			if rs, ok := r.(string); ok {
				required = append(required, rs)
			}
		}
		if ap, ok := sc["additionalProperties"]; ok && ap != false {
			open = true
		}
		for _, part := range listOf(sc["allOf"]) {
			if pm, ok := s.resolve(part).(map[string]any); ok {
				walk(pm)
			}
		}
	}
	walk(schema)
	return props, required, open
}

func mapOf(v any) map[string]any { m, _ := v.(map[string]any); return m }
func listOf(v any) []any         { l, _ := v.([]any); return l }

// check validates value against schema at path. strict: an object with
// declared properties may have no other key.
func (s *Spec) check(value any, schemaV any, path string, strict bool) []string {
	schema, ok := s.resolve(schemaV).(map[string]any)
	if !ok || len(schema) == 0 {
		return nil
	}
	types := s.types(schema)
	if value == nil {
		if slices.Contains(types, "null") || s.anyNull(schema) {
			return nil
		}
		if len(types) == 0 && schema["oneOf"] == nil && schema["anyOf"] == nil && schema["allOf"] == nil {
			return nil
		}
		return []string{path + ": null isn't allowed"}
	}
	for _, key := range []string{"oneOf", "anyOf"} {
		alts := listOf(schema[key])
		if len(alts) == 0 {
			continue
		}
		var all []string
		matched := false
		for _, alt := range alts {
			errs := s.check(value, alt, path, strict)
			if len(errs) == 0 {
				matched = true
				break
			}
			all = append(all, errs...)
		}
		if !matched {
			return append([]string{path + ": matches none of " + key}, all...)
		}
	}

	var errs []string
	if e, ok := schema["enum"].([]any); ok {
		found := false
		for _, x := range e {
			if fmt.Sprint(x) == fmt.Sprint(value) {
				found = true
			}
		}
		if !found {
			errs = append(errs, fmt.Sprintf("%s: %v isn't one of %v", path, value, e))
		}
	}

	t := typeOf(schema)
	if t == "" && (schema["properties"] != nil || schema["allOf"] != nil) {
		t = "object"
	}
	switch t {
	case "object":
		obj, ok := value.(map[string]any)
		if !ok {
			return append(errs, path+": not an object")
		}
		props, required, open := s.objectShape(schema)
		for _, r := range required {
			if _, ok := obj[r]; !ok {
				errs = append(errs, fmt.Sprintf("%s: required field %q missing", path, r))
			}
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		ap := schema["additionalProperties"]
		for _, k := range keys {
			p, ok := props[k]
			if !ok {
				if apm, isMap := s.resolve(ap).(map[string]any); isMap {
					errs = append(errs, s.check(obj[k], apm, path+"."+k, strict)...)
				} else if strict && !open && len(props) > 0 {
					errs = append(errs, fmt.Sprintf("%s: field %q isn't in the spec", path, k))
				}
				continue
			}
			errs = append(errs, s.check(obj[k], p, path+"."+k, strict)...)
		}
	case "array":
		arr, ok := value.([]any)
		if !ok {
			return append(errs, path+": not an array")
		}
		for i, x := range arr {
			errs = append(errs, s.check(x, schema["items"], fmt.Sprintf("%s[%d]", path, i), strict)...)
		}
	case "string":
		str, ok := value.(string)
		if !ok {
			return append(errs, fmt.Sprintf("%s: %v is not a string", path, value))
		}
		switch schema["format"] {
		case "date":
			if _, err := time.Parse(time.DateOnly, str); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %q isn't a date", path, str))
			}
		case "date-time":
			if _, err := time.Parse(time.RFC3339, str); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %q isn't a date-time", path, str))
			}
		}
	case "integer":
		f, ok := value.(float64)
		if !ok || f != math.Trunc(f) {
			errs = append(errs, fmt.Sprintf("%s: %v is not an integer", path, value))
		}
	case "number":
		if _, ok := value.(float64); !ok {
			errs = append(errs, fmt.Sprintf("%s: %v is not a number", path, value))
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			errs = append(errs, fmt.Sprintf("%s: %v is not a boolean", path, value))
		}
	}
	return errs
}

// anyNull: the schema's oneOf/anyOf/allOf allows null.
func (s *Spec) anyNull(schema map[string]any) bool {
	for _, key := range []string{"oneOf", "anyOf", "allOf"} {
		for _, alt := range listOf(schema[key]) {
			am, _ := s.resolve(alt).(map[string]any)
			if slices.Contains(s.types(am), "null") || s.anyNull(am) {
				return true
			}
		}
	}
	return false
}
