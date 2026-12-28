package apicontract

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Route is one route of the router and the facts of its handler.
type Route struct {
	Method string
	Path   string
	Facts  *Facts
}

// Compare checks routes against the spec. It returns every mismatch, by
// operation ("" for ones about the whole router).
func (s *Spec) Compare(routes []Route) map[string][]string {
	out := map[string][]string{}
	add := func(key string, format string, args ...any) {
		out[key] = append(out[key], fmt.Sprintf(format, args...))
	}

	seen := map[string]bool{}
	for _, r := range routes {
		op, ok := s.Operation(r.Method, r.Path)
		key := r.Method + " " + r.Path
		seen[key] = true
		if !ok {
			add("", "%s is a route, but isn't in the spec", key)
			continue
		}
		for _, e := range s.compareOperation(op, r.Facts) {
			add(key, "%s", e)
		}
	}
	for _, op := range s.Operations() {
		if !seen[op.String()] {
			add("", "%s is in the spec, but isn't a route", op)
		}
	}
	return out
}

func (s *Spec) compareOperation(op Operation, f *Facts) []string {
	var errs []string
	errs = append(errs, f.Unresolved...)

	errs = append(errs, compareNames("path parameter", keys(f.PathParams), keys(op.Params("path")))...)
	errs = append(errs, compareNames("query parameter", keys(f.QueryParams), keys(op.Params("query")))...)
	errs = append(errs, compareNames("request header", lower(keys(f.ReqHeaders)), lower(keys(op.Params("header"))))...)

	schema, hasBody := s.RequestBody(op)
	switch {
	case len(f.Bodies) == 0 && hasBody:
		errs = append(errs, "the spec has a request body, but the handler never reads one")
	case len(f.Bodies) > 0 && !hasBody:
		errs = append(errs, fmt.Sprintf("the handler reads a request body (%s), but the spec has none", f.Bodies[0]))
	case len(f.Bodies) > 0 && schema == nil:
		errs = append(errs, "the handler reads a JSON request body, but the spec's isn't JSON")
	default:
		for _, b := range f.Bodies {
			errs = append(errs, prefix("request body: ", s.compareShape(b, schema, "$", false))...)
		}
	}

	errs = append(errs, s.compareResponses(op, f)...)
	return dedupeMessages(errs)
}

// dedupeMessages drops repeats, ignoring the "(as at file:line)" part.
func dedupeMessages(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range in {
		key := e
		if i := strings.Index(e, " (as at "); i >= 0 {
			if j := strings.Index(e[i:], ")"); j >= 0 {
				key = e[:i] + e[i+j+1:]
			}
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, e)
		}
	}
	return out
}

func (s *Spec) compareResponses(op Operation, f *Facts) []string {
	var errs []string
	documented := s.Responses(op)
	possible := map[string]bool{}
	var specHeaders []string
	for _, r := range documented {
		specHeaders = append(specHeaders, r.Headers...)
	}
	errs = append(errs, compareNames("response header", lower(keys(f.RespHeaders)), lower(dedupe(specHeaders)))...)

	for _, w := range f.Responses {
		for _, status := range w.Statuses {
			code := strconv.Itoa(status)
			possible[code] = true
			r, ok := documented[code]
			if !ok {
				if !w.Dynamic && !w.Indirect {
					errs = append(errs, fmt.Sprintf("the handler writes %s (as at %s), but the spec doesn't document it", code, w.At))
				}
				continue
			}
			where := code + " response: "
			switch {
			case w.Raw:
				if r.JSON != nil {
					errs = append(errs, where+"the handler writes raw bytes, but the spec says JSON")
				}
				for _, m := range w.Media {
					if len(r.Media) > 0 && !slices.Contains(r.Media, m) {
						errs = append(errs, fmt.Sprintf("%sthe handler sends %s, but the spec says %v", where, m, r.Media))
					}
				}
			case w.Body == nil:
				if len(r.Media) > 0 {
					errs = append(errs, where+"the handler writes no body, but the spec has one")
				}
			default:
				if r.JSON == nil {
					errs = append(errs, fmt.Sprintf("%sthe handler writes JSON (%s), but the spec's response isn't JSON", where, w.Body))
					continue
				}
				errs = append(errs, prefix(where, s.compareShape(w.Body, r.JSON, "$", true))...)
			}
		}
	}
	for code := range documented {
		if !possible[code] {
			errs = append(errs, fmt.Sprintf("the spec documents a %s response, but the handler never writes one", code))
		}
	}
	return errs
}

// compareShape checks a Go shape against a schema in both directions.
// response: the shape is written (null and omitted fields matter); else it
// is read from a request.
func (s *Spec) compareShape(sh *Shape, schemaV any, path string, response bool) []string {
	schema, ok := s.resolve(schemaV).(map[string]any)
	if !ok || len(schema) == 0 || sh == nil || sh.Kind == "any" {
		return nil
	}
	var errs []string
	nullable := slices.Contains(s.types(schema), "null") || s.anyNull(schema)
	if response && sh.Nullable && !nullable && path != "$" {
		errs = append(errs, fmt.Sprintf("%s: the handler may write null (%s), but the spec doesn't allow null", path, sh))
	}
	for _, key := range []string{"oneOf", "anyOf"} {
		var alts []any
		for _, alt := range listOf(schema[key]) {
			am, _ := s.resolve(alt).(map[string]any)
			if t := s.types(am); len(t) == 1 && t[0] == "null" {
				continue
			}
			alts = append(alts, alt)
		}
		if len(alts) == 0 {
			continue
		}
		var all []string
		inner := *sh
		inner.Nullable = false // null was checked above
		for _, alt := range alts {
			e := s.compareShape(&inner, alt, path, response)
			if len(e) == 0 {
				return errs
			}
			all = append(all, e...)
		}
		return append(append(errs, fmt.Sprintf("%s: %s matches none of the spec's %s", path, sh, key)), all...)
	}

	t := typeOf(schema)
	if t == "" && (schema["properties"] != nil || schema["allOf"] != nil) {
		t = "object"
	}
	if t == "" {
		return errs
	}
	want := map[string]string{"map": "object"}[sh.Kind]
	if want == "" {
		want = sh.Kind
	}
	if want != t && !(want == "integer" && t == "number") {
		return append(errs, fmt.Sprintf("%s: the handler uses %s, but the spec says %s", path, sh, t))
	}
	switch sh.Kind {
	case "object":
		props, required, open := s.objectShape(schema)
		ap, apIsSchema := s.resolve(schema["additionalProperties"]).(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(sh.Fields)) {
			field := sh.Fields[name]
			p, ok := props[name]
			switch {
			case ok:
				errs = append(errs, s.compareShape(field.Shape, p, path+"."+name, response)...)
			case apIsSchema:
				errs = append(errs, s.compareShape(field.Shape, ap, path+"."+name, response)...)
			case !open:
				errs = append(errs, fmt.Sprintf("%s: the handler %s field %q, but the spec doesn't name it", path, verb(response), name))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(props)) {
			if _, ok := sh.Fields[name]; !ok {
				errs = append(errs, fmt.Sprintf("%s: the spec names field %q, but the handler never %s it", path, name, map[bool]string{true: "writes", false: "reads"}[response]))
			}
		}
		for _, name := range required {
			if field, ok := sh.Fields[name]; ok && response && field.Optional {
				errs = append(errs, fmt.Sprintf("%s: the spec says %q is required, but the handler leaves it out when empty", path, name))
			}
		}
		if !response {
			for _, name := range slices.Sorted(maps.Keys(sh.Fields)) {
				if sh.Fields[name].Required && !slices.Contains(required, name) {
					errs = append(errs, fmt.Sprintf("%s: the handler requires %q, but the spec doesn't mark it required", path, name))
				}
			}
		}
	case "map":
		props, _, _ := s.objectShape(schema)
		if len(props) > 0 {
			errs = append(errs, fmt.Sprintf("%s: the handler uses a map (%s), but the spec names fixed fields", path, sh))
		}
		if ap, ok := s.resolve(schema["additionalProperties"]).(map[string]any); ok {
			errs = append(errs, s.compareShape(sh.Elem, ap, path+".*", response)...)
		}
	case "array":
		errs = append(errs, s.compareShape(sh.Elem, schema["items"], path+"[]", response)...)
	case "string":
		if f, ok := schema["format"].(string); ok && sh.Format != "" && (f == "date" || f == "date-time") && f != sh.Format {
			errs = append(errs, fmt.Sprintf("%s: the handler uses a %s, but the spec says %s", path, sh.Format, f))
		}
	}
	return errs
}

func verb(response bool) string {
	if response {
		return "writes"
	}
	return "reads"
}

// compareNames reports names one side has and the other doesn't.
func compareNames(what string, handler, spec []string) []string {
	var errs []string
	for _, n := range handler {
		if !slices.Contains(spec, n) {
			errs = append(errs, fmt.Sprintf("the handler reads %s %q, but the spec doesn't name it", what, n))
		}
	}
	for _, n := range spec {
		if !slices.Contains(handler, n) {
			errs = append(errs, fmt.Sprintf("the spec names %s %q, but the handler never reads it", what, n))
		}
	}
	if what == "response header" {
		for i := range errs {
			errs[i] = strings.Replace(strings.Replace(errs[i], "reads", "sets", 1), "never reads", "never sets", 1)
		}
	}
	return errs
}

func keys[V any](m map[string]V) []string {
	out := slices.Collect(maps.Keys(m))
	sort.Strings(out)
	return out
}

func lower(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(s)
	}
	return out
}

func dedupe(in []string) []string {
	sort.Strings(in)
	return slices.Compact(in)
}
