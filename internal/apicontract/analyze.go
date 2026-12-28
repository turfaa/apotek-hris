package apicontract

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"reflect"
	"slices"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/typeutil"
)

// Facts are what a handler really reads and writes, found in its code.
type Facts struct {
	PathParams  map[string]bool
	QueryParams map[string]bool
	// ReqHeaders are the request headers it reads; RespHeaders the response
	// headers it sets (Content-Type left out: it is in Responses).
	ReqHeaders  map[string]bool
	RespHeaders map[string]bool
	// Bodies are the types it decodes the request body into.
	Bodies    []*Shape
	Responses []Written
	// Unresolved are things the analysis couldn't follow. They fail the
	// check, so nothing is skipped silently.
	Unresolved []string
}

// Written is one response a handler can write.
type Written struct {
	// Statuses it may have: one constant, or every value a status field is
	// ever given (Dynamic).
	Statuses []int
	Dynamic  bool
	// Body is the JSON body's shape; nil with Raw false means no body.
	Body *Shape
	// Indirect: written by a shared helper the handler calls, such as an
	// error mapper. Such a status is possible, but the spec needn't
	// document it.
	Indirect bool
	// Raw: a body written as bytes (a file, HTML), with the content types
	// the handler sets.
	Raw   bool
	Media []string
	At    string
}

// Shape is the JSON shape of a Go type, as encoding/json/v2 reads or writes
// it.
type Shape struct {
	Kind     string // object, map, array, string, integer, number, boolean, any
	Nullable bool
	Format   string // date, date-time
	Fields   map[string]*Field
	Elem     *Shape
	GoType   string
}

// Field is one field of an object shape.
type Field struct {
	Shape *Shape
	// Optional: left out when empty (omitempty, omitzero).
	Optional bool
	// Required: validated as required (validate:"required").
	Required bool
}

func (s *Shape) String() string {
	if s == nil {
		return "nothing"
	}
	if s.GoType != "" {
		return s.Kind + " (" + s.GoType + ")"
	}
	return s.Kind
}

// leafTypes are types from outside the module that marshal themselves.
var leafTypes = map[string]Shape{
	"github.com/shopspring/decimal.Decimal": {Kind: "string"},
	"github.com/turfaa/go-date.Date":        {Kind: "string", Format: "date"},
	"time.Time":                             {Kind: "string", Format: "date-time"},
	"encoding/json/jsontext.Value":          {Kind: "any"},
	"encoding/json.RawMessage":              {Kind: "any"},
}

// Analyzer reads the module's code once and analyzes handlers in it.
type Analyzer struct {
	module    string
	pkgs      []*packages.Package
	funcs     map[string]funcDecl             // by runtime name
	byObj     map[*types.Func]funcDecl        // declarations in the module
	fieldVals map[*types.Var][]constant.Value // constants ever given to a struct field
}

type funcDecl struct {
	decl *ast.FuncDecl
	pkg  *packages.Package
}

// NewAnalyzer loads the module in dir (its root).
func NewAnalyzer(dir string) (*Analyzer, error) {
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedModule,
		Dir:  dir,
	}
	pkgs, err := packages.Load(cfg, "./...")
	if err != nil {
		return nil, fmt.Errorf("load packages: %w", err)
	}
	a := &Analyzer{funcs: map[string]funcDecl{}, byObj: map[*types.Func]funcDecl{}, fieldVals: map[*types.Var][]constant.Value{}, pkgs: pkgs}
	for _, p := range pkgs {
		if len(p.Errors) > 0 {
			return nil, fmt.Errorf("load %s: %v", p.PkgPath, p.Errors[0])
		}
		if p.Module != nil {
			a.module = p.Module.Path
		}
		for _, f := range p.Syntax {
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				obj, ok := p.TypesInfo.Defs[fd.Name].(*types.Func)
				if !ok {
					continue
				}
				a.funcs[runtimeName(obj)] = funcDecl{fd, p}
				a.byObj[obj] = funcDecl{fd, p}
			}
			ast.Inspect(f, func(n ast.Node) bool {
				cl, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				for _, el := range cl.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, ok := kv.Key.(*ast.Ident)
					if !ok {
						continue
					}
					field, ok := p.TypesInfo.Uses[key].(*types.Var)
					if !ok || !field.IsField() {
						continue
					}
					if tv := p.TypesInfo.Types[kv.Value]; tv.Value != nil {
						a.fieldVals[field] = append(a.fieldVals[field], tv.Value)
					}
				}
				return true
			})
		}
	}
	return a, nil
}

// runtimeName names a function as runtime.FuncForPC does:
// pkg.F, pkg.T.M or pkg.(*T).M.
func runtimeName(f *types.Func) string {
	sig := f.Signature()
	if sig.Recv() == nil {
		return f.Pkg().Path() + "." + f.Name()
	}
	t := sig.Recv().Type()
	ptr := false
	if p, ok := t.(*types.Pointer); ok {
		t, ptr = p.Elem(), true
	}
	named, _ := types.Unalias(t).(*types.Named)
	if named == nil {
		return ""
	}
	if ptr {
		return f.Pkg().Path() + ".(*" + named.Obj().Name() + ")." + f.Name()
	}
	return f.Pkg().Path() + "." + named.Obj().Name() + "." + f.Name()
}

// Analyze finds the facts of the handler that runtime.FuncForPC names
// handler (a method value's "-fm" and a closure's ".funcN" suffixes are
// fine: a closure is analyzed with the function around it).
func (a *Analyzer) Analyze(handler string) (*Facts, error) {
	name := strings.TrimSuffix(handler, "-fm")
	for {
		i := strings.LastIndex(name, ".func")
		if i < 0 || strings.ContainsAny(name[i+5:], "./") {
			break
		}
		name = name[:i]
	}
	fd, ok := a.funcs[name]
	if !ok {
		return nil, fmt.Errorf("no declaration of %s in the module", handler)
	}
	facts := &Facts{PathParams: map[string]bool{}, QueryParams: map[string]bool{}, ReqHeaders: map[string]bool{}, RespHeaders: map[string]bool{}}
	w := &walker{a: a, facts: facts}
	w.visit(frame{pkg: fd.pkg}, fd.decl.Body, nil)
	return facts, nil
}

type binding struct {
	expr ast.Expr
	fr   frame
}

type frame struct {
	pkg *packages.Package
	env map[*types.Var]binding
}

type walker struct {
	a     *Analyzer
	facts *Facts
	// contentTypes set on the response so far, for raw bodies.
	contentTypes []string
	raw          []string
	depth        int
}

func (w *walker) add(r Written) {
	r.Indirect = w.depth > 0
	w.facts.Responses = append(w.facts.Responses, r)
}

func (w *walker) pos(fr frame, n ast.Node) string {
	p := fr.pkg.Fset.Position(n.Pos())
	file := p.Filename
	if i := strings.Index(file, "/internal/"); i >= 0 {
		file = file[i+1:]
	} else if i := strings.Index(file, "/pkg/"); i >= 0 {
		file = file[i+1:]
	} else if i := strings.Index(file, "/docs/"); i >= 0 {
		file = file[i+1:]
	}
	return fmt.Sprintf("%s:%d", file, p.Line)
}

func (w *walker) unresolved(fr frame, n ast.Node, format string, args ...any) {
	w.facts.Unresolved = append(w.facts.Unresolved, w.pos(fr, n)+": "+fmt.Sprintf(format, args...))
}

func (w *walker) visit(fr frame, body ast.Node, stack []*ast.FuncDecl) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.IndexExpr:
			if isNamed(fr.pkg.TypesInfo.TypeOf(n.X), "net/url", "Values") {
				w.addConst(fr, n.Index, w.facts.QueryParams, "query parameter")
			}
		case *ast.CallExpr:
			w.call(fr, n, stack)
		}
		return true
	})
	w.flushRaw()
}

// flushRaw records a raw body written in the function just walked.
func (w *walker) flushRaw() {
	if len(w.raw) == 0 {
		return
	}
	w.add(Written{Statuses: []int{200}, Raw: true, Media: slices.Clone(w.contentTypes), At: w.raw[0]})
	w.raw = nil
}

func (w *walker) call(fr frame, call *ast.CallExpr, stack []*ast.FuncDecl) {
	info := fr.pkg.TypesInfo
	fn, ok := typeutil.Callee(info, call).(*types.Func)
	if !ok {
		return
	}
	switch fn.FullName() {
	case "github.com/go-chi/chi/v5.URLParam":
		w.addConst(fr, call.Args[1], w.facts.PathParams, "path parameter")
	case "(net/url.Values).Get", "(net/url.Values).Has", "(*net/http.Request).FormValue":
		w.addConst(fr, call.Args[0], w.facts.QueryParams, "query parameter")
	case "(net/http.Header).Get", "(net/http.Header).Values":
		if !w.isResponseHeader(fr, call) {
			w.addConst(fr, call.Args[0], w.facts.ReqHeaders, "request header")
		}
	case "(net/http.Header).Set", "(net/http.Header).Add":
		if !w.isResponseHeader(fr, call) {
			return
		}
		v, ok := w.constOf(fr, call.Args[0])
		if !ok {
			w.unresolved(fr, call, "response header name isn't a constant")
			return
		}
		name := constant.StringVal(v)
		if strings.EqualFold(name, "Content-Length") {
			return
		}
		if strings.EqualFold(name, "Content-Type") {
			if ct, ok := w.constOf(fr, call.Args[1]); ok {
				media, _, _ := strings.Cut(constant.StringVal(ct), ";")
				w.contentTypes = append(w.contentTypes, strings.TrimSpace(media))
			} else {
				w.unresolved(fr, call, "Content-Type isn't a constant")
			}
			return
		}
		w.facts.RespHeaders[name] = true
	case "encoding/json/v2.UnmarshalRead", "encoding/json/v2.Unmarshal", "encoding/json.Unmarshal":
		if !w.isRequestBody(fr, call.Args[0]) {
			return
		}
		w.decodeInto(fr, call, call.Args[1])
	case "(*encoding/json.Decoder).Decode":
		w.decodeInto(fr, call, call.Args[0])
	case "github.com/turfaa/apotek-hris/pkg/httpx.Ok":
		w.respond(fr, call, []int{200}, false, call.Args[1])
	case "github.com/turfaa/apotek-hris/pkg/httpx.Status":
		statuses, dynamic := w.statuses(fr, call.Args[2])
		w.respond(fr, call, statuses, dynamic, call.Args[1])
	case "github.com/turfaa/apotek-hris/pkg/httpx.Error":
		statuses, dynamic := w.statuses(fr, call.Args[2])
		t := w.a.lookupType("github.com/turfaa/apotek-hris/pkg/httpx", "ErrorResponse")
		w.add(Written{Statuses: statuses, Dynamic: dynamic, Body: w.a.shapeOfType(t, nil, &w.facts.Unresolved), At: w.pos(fr, call)})
	case "github.com/turfaa/apotek-hris/pkg/httpx.Template":
		w.add(Written{Statuses: []int{200}, Raw: true, Media: []string{"text/html"}, At: w.pos(fr, call)})
	case "(net/http.ResponseWriter).WriteHeader":
		statuses, dynamic := w.statuses(fr, call.Args[0])
		w.add(Written{Statuses: statuses, Dynamic: dynamic, Raw: true, Media: slices.Clone(w.contentTypes), At: w.pos(fr, call)})
	case "(net/http.ResponseWriter).Write", "io.Copy", "net/http.ServeContent":
		w.raw = append(w.raw, w.pos(fr, call))
	default:
		w.follow(fr, call, fn, stack)
	}
}

// follow walks into a module function that is handed the request, the
// response writer, its headers or the query, with its arguments bound.
func (w *walker) follow(fr frame, call *ast.CallExpr, fn *types.Func, stack []*ast.FuncDecl) {
	fd, ok := w.a.byObj[fn.Origin()]
	if !ok {
		return
	}
	sig := fn.Origin().Signature()
	relevant := false
	for i := range sig.Params().Len() {
		if isHTTPType(sig.Params().At(i).Type()) {
			relevant = true
		}
	}
	if recv := sig.Recv(); recv != nil && isHTTPType(recv.Type()) {
		relevant = true
	}
	// A Write helper on the response writer, such as a zip writer, is a raw
	// body too.
	if !relevant || slices.Contains(stack, fd.decl) || len(stack) > 10 {
		return
	}
	env := map[*types.Var]binding{}
	for i := range sig.Params().Len() {
		if i < len(call.Args) && !(sig.Variadic() && i == sig.Params().Len()-1) {
			env[sig.Params().At(i)] = binding{expr: call.Args[i], fr: fr}
		}
	}
	// The parameters are declared in fd.decl; their objects are the ones in
	// the declaration, which Origin's signature shares.
	saved := w.raw
	w.raw = nil
	w.depth++
	w.visit(frame{pkg: fd.pkg, env: env}, fd.decl.Body, append(stack, fd.decl))
	w.depth--
	w.raw = append(saved, w.raw...)
}

func isHTTPType(t types.Type) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	return isNamed(t, "net/http", "Request") || isNamed(t, "net/http", "ResponseWriter") || isNamed(t, "net/url", "Values") || isNamed(t, "net/http", "Header")
}

func isNamed(t types.Type, pkg, name string) bool {
	if t == nil {
		return false
	}
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == pkg && n.Obj().Name() == name
}

// isResponseHeader: the header call's receiver is w.Header().
func (w *walker) isResponseHeader(fr frame, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	inner, ok := ast.Unparen(sel.X).(*ast.CallExpr)
	if !ok {
		return false
	}
	fn, ok := typeutil.Callee(fr.pkg.TypesInfo, inner).(*types.Func)
	return ok && fn.FullName() == "(net/http.ResponseWriter).Header"
}

// isRequestBody: e is r.Body of a request.
func (w *walker) isRequestBody(fr frame, e ast.Expr) bool {
	e = ast.Unparen(e)
	if id, ok := e.(*ast.Ident); ok {
		if b, ok := w.binding(fr, id); ok {
			return w.isRequestBody(b.fr, b.expr)
		}
	}
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Body" {
		return false
	}
	t := fr.pkg.TypesInfo.TypeOf(sel.X)
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	return isNamed(t, "net/http", "Request")
}

func (w *walker) binding(fr frame, id *ast.Ident) (binding, bool) {
	v, ok := fr.pkg.TypesInfo.Uses[id].(*types.Var)
	if !ok {
		return binding{}, false
	}
	b, ok := fr.env[v]
	return b, ok
}

func (w *walker) constOf(fr frame, e ast.Expr) (constant.Value, bool) {
	e = ast.Unparen(e)
	if tv, ok := fr.pkg.TypesInfo.Types[e]; ok && tv.Value != nil {
		return tv.Value, true
	}
	if id, ok := e.(*ast.Ident); ok {
		if b, ok := w.binding(fr, id); ok {
			return w.constOf(b.fr, b.expr)
		}
	}
	return nil, false
}

func (w *walker) addConst(fr frame, e ast.Expr, into map[string]bool, what string) {
	v, ok := w.constOf(fr, e)
	if !ok || v.Kind() != constant.String {
		w.unresolved(fr, e, "%s name isn't a constant", what)
		return
	}
	into[constant.StringVal(v)] = true
}

// statuses resolves a status code: a constant, or a struct field, whose
// every constant value in the module is a possible status.
func (w *walker) statuses(fr frame, e ast.Expr) ([]int, bool) {
	if v, ok := w.constOf(fr, e); ok {
		n, _ := constant.Int64Val(v)
		return []int{int(n)}, false
	}
	e = ast.Unparen(e)
	if id, ok := e.(*ast.Ident); ok {
		if b, ok := w.binding(fr, id); ok {
			return w.statuses(b.fr, b.expr)
		}
	}
	if sel, ok := e.(*ast.SelectorExpr); ok {
		if s, ok := fr.pkg.TypesInfo.Selections[sel]; ok && s.Kind() == types.FieldVal {
			field := s.Obj().(*types.Var)
			var out []int
			for _, v := range w.a.fieldVals[field] {
				n, _ := constant.Int64Val(v)
				if !slices.Contains(out, int(n)) {
					out = append(out, int(n))
				}
			}
			sort.Ints(out)
			if len(out) > 0 {
				return out, true
			}
		}
	}
	w.unresolved(fr, e, "status code isn't a constant or a struct field given constants")
	return nil, false
}

func (w *walker) typeOf(fr frame, e ast.Expr) (types.Type, ast.Expr, frame) {
	e = ast.Unparen(e)
	if id, ok := e.(*ast.Ident); ok {
		if b, ok := w.binding(fr, id); ok {
			return w.typeOf(b.fr, b.expr)
		}
	}
	return fr.pkg.TypesInfo.TypeOf(e), e, fr
}

func (w *walker) decodeInto(fr frame, call *ast.CallExpr, target ast.Expr) {
	t, _, _ := w.typeOf(fr, target)
	p, ok := t.(*types.Pointer)
	if !ok {
		w.unresolved(fr, call, "request body decoded into %v, not a pointer", t)
		return
	}
	w.facts.Bodies = append(w.facts.Bodies, w.a.decodeShape(p.Elem(), &w.facts.Unresolved))
}

func (w *walker) respond(fr frame, call *ast.CallExpr, statuses []int, dynamic bool, v ast.Expr) {
	shape, none := w.shapeOfExpr(fr, v)
	out := Written{Statuses: statuses, Dynamic: dynamic, At: w.pos(fr, call)}
	if !none {
		out.Body = shape
	}
	w.add(out)
}

// shapeOfExpr is the JSON shape of a value; none is true for a nil value
// (no body).
func (w *walker) shapeOfExpr(fr frame, e ast.Expr) (shape *Shape, none bool) {
	e = ast.Unparen(e)
	if id, ok := e.(*ast.Ident); ok {
		if id.Name == "nil" && fr.pkg.TypesInfo.Uses[id] == types.Universe.Lookup("nil") {
			return nil, true
		}
		if b, ok := w.binding(fr, id); ok {
			return w.shapeOfExpr(b.fr, b.expr)
		}
	}
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		if cl, ok := ast.Unparen(u.X).(*ast.CompositeLit); ok {
			return w.shapeOfExpr(fr, cl)
		}
	}
	t := fr.pkg.TypesInfo.TypeOf(e)
	if cl, ok := e.(*ast.CompositeLit); ok {
		if _, ok := t.Underlying().(*types.Map); ok {
			obj := &Shape{Kind: "object", Fields: map[string]*Field{}, GoType: "map literal"}
			for _, el := range cl.Elts {
				kv := el.(*ast.KeyValueExpr)
				k, ok := w.constOf(fr, kv.Key)
				if !ok {
					w.unresolved(fr, kv, "map key isn't a constant")
					continue
				}
				vs, _ := w.shapeOfExpr(fr, kv.Value)
				obj.Fields[constant.StringVal(k)] = &Field{Shape: vs}
			}
			return obj, false
		}
	}
	if isInterface(t) {
		w.unresolved(fr, e, "body is an interface (%v): its JSON shape is unknown", t)
		return &Shape{Kind: "any"}, false
	}
	return w.a.shapeOfType(t, nil, &w.facts.Unresolved), false
}

func isInterface(t types.Type) bool {
	_, ok := t.Underlying().(*types.Interface)
	return ok
}

func (a *Analyzer) lookupType(pkg, name string) types.Type {
	for _, p := range a.pkgs {
		if p.PkgPath == pkg {
			return p.Types.Scope().Lookup(name).Type()
		}
	}
	panic("no type " + pkg + "." + name)
}

// shapeOfType is the JSON shape encoding/json/v2 gives t.
func (a *Analyzer) shapeOfType(t types.Type, seen []types.Type, unresolved *[]string) *Shape {
	return a.shapeFor(t, seen, unresolved, false)
}

// decodeShape is the shape encoding/json/v2 reads into t: like the shape
// it writes, but a type's own MarshalJSON doesn't count, only its
// UnmarshalJSON.
func (a *Analyzer) decodeShape(t types.Type, unresolved *[]string) *Shape {
	return a.shapeFor(t, nil, unresolved, true)
}

func (a *Analyzer) shapeFor(t types.Type, seen []types.Type, unresolved *[]string, decode bool) *Shape {
	t = types.Unalias(t)
	for _, s := range seen {
		if types.Identical(s, t) {
			return &Shape{Kind: "any", GoType: "recursive " + t.String()}
		}
	}
	seen = append(seen, t)
	if n, ok := t.(*types.Named); ok && n.Obj().Pkg() != nil {
		full := n.Obj().Pkg().Path() + "." + n.Obj().Name()
		if leaf, ok := leafTypes[full]; ok {
			leaf.GoType = full
			return &leaf
		}
		if decode {
			if hasMethod(n, "UnmarshalText") {
				return &Shape{Kind: "string", GoType: full}
			}
			if hasMethod(n, "UnmarshalJSON") || hasMethod(n, "UnmarshalJSONFrom") {
				// It reads what it writes: its MarshalJSON's shape.
				if m := a.marshalMethod(n); m != nil {
					s := a.shapeOfMarshaler(m, seen, unresolved)
					s.GoType = full
					return s
				}
				*unresolved = append(*unresolved, full+" unmarshals itself: add it to leafTypes")
				return &Shape{Kind: "any", GoType: full}
			}
		} else {
			if m := a.marshalMethod(n); m != nil {
				s := a.shapeOfMarshaler(m, seen, unresolved)
				s.GoType = full
				return s
			}
			if hasMethod(n, "MarshalText") {
				return &Shape{Kind: "string", GoType: full}
			}
			if hasMethod(n, "MarshalJSON") || hasMethod(n, "MarshalJSONTo") {
				*unresolved = append(*unresolved, full+" marshals itself outside the module: add it to leafTypes")
				return &Shape{Kind: "any", GoType: full}
			}
		}
	}
	name := t.String()
	if strings.HasPrefix(name, a.module) {
		name = strings.TrimPrefix(name, a.module+"/")
	}
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		inner := *a.shapeFor(u.Elem(), seen, unresolved, decode)
		inner.Nullable = true
		return &inner
	case *types.Slice:
		if b, ok := u.Elem().Underlying().(*types.Basic); ok && b.Kind() == types.Byte {
			return &Shape{Kind: "string", GoType: name}
		}
		return &Shape{Kind: "array", Elem: a.shapeFor(u.Elem(), seen, unresolved, decode), GoType: name}
	case *types.Array:
		return &Shape{Kind: "array", Elem: a.shapeFor(u.Elem(), seen, unresolved, decode), GoType: name}
	case *types.Map:
		return &Shape{Kind: "map", Elem: a.shapeFor(u.Elem(), seen, unresolved, decode), GoType: name}
	case *types.Struct:
		s := &Shape{Kind: "object", Fields: map[string]*Field{}, GoType: name}
		a.structFields(u, s, seen, unresolved, decode)
		return s
	case *types.Interface:
		return &Shape{Kind: "any", GoType: name}
	case *types.Basic:
		switch {
		case u.Info()&types.IsInteger != 0:
			return &Shape{Kind: "integer", GoType: name}
		case u.Info()&types.IsFloat != 0:
			return &Shape{Kind: "number", GoType: name}
		case u.Info()&types.IsString != 0:
			return &Shape{Kind: "string", GoType: name}
		case u.Info()&types.IsBoolean != 0:
			return &Shape{Kind: "boolean", GoType: name}
		}
	}
	*unresolved = append(*unresolved, "no JSON shape for "+t.String())
	return &Shape{Kind: "any", GoType: name}
}

func (a *Analyzer) structFields(st *types.Struct, into *Shape, seen []types.Type, unresolved *[]string, decode bool) {
	for i := range st.NumFields() {
		f := st.Field(i)
		tag := reflect.StructTag(st.Tag(i))
		jsonTag, hasTag := tag.Lookup("json")
		name, opts, _ := strings.Cut(jsonTag, ",")
		if name == "-" && opts == "" {
			continue
		}
		options := strings.Split(opts, ",")
		ft := f.Type()
		if p, ok := ft.Underlying().(*types.Pointer); ok && f.Embedded() {
			ft = p.Elem()
		}
		if _, isStruct := ft.Underlying().(*types.Struct); isStruct && (f.Embedded() && name == "" || slices.Contains(options, "inline")) {
			if _, marshals := a.marshalMethodOf(ft); decode || !marshals {
				a.structFields(ft.Underlying().(*types.Struct), into, seen, unresolved, decode)
				continue
			}
		}
		if !f.Exported() || slices.Contains(options, "unknown") {
			continue
		}
		if !hasTag || name == "" {
			name = f.Name()
		}
		shape := a.shapeFor(f.Type(), seen, unresolved, decode)
		if slices.Contains(options, "string") && (shape.Kind == "integer" || shape.Kind == "number") {
			shape = &Shape{Kind: "string", Nullable: shape.Nullable, GoType: shape.GoType}
		}
		optional := slices.Contains(options, "omitempty") || slices.Contains(options, "omitzero")
		if optional && shape.Nullable && !decode {
			// A nil pointer is left out, not written as null.
			c := *shape
			c.Nullable = false
			shape = &c
		}
		required := slices.Contains(strings.Split(tag.Get("validate"), ","), "required")
		into.Fields[name] = &Field{Shape: shape, Optional: optional, Required: required}
	}
}

func (a *Analyzer) marshalMethodOf(t types.Type) (*funcDecl, bool) {
	n, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return nil, false
	}
	m := a.marshalMethod(n)
	return m, m != nil || hasMethod(n, "MarshalJSON") || hasMethod(n, "MarshalJSONTo")
}

// marshalMethod is the module's MarshalJSON of n, if it has one.
func (a *Analyzer) marshalMethod(n *types.Named) *funcDecl {
	for i := range n.NumMethods() {
		m := n.Method(i)
		if m.Name() == "MarshalJSON" || m.Name() == "MarshalJSONTo" {
			if fd, ok := a.byObj[m]; ok {
				return &fd
			}
		}
	}
	return nil
}

func hasMethod(n *types.Named, name string) bool {
	obj, _, _ := types.LookupFieldOrMethod(types.NewPointer(n), true, n.Obj().Pkg(), name)
	_, ok := obj.(*types.Func)
	return ok
}

// shapeOfMarshaler reads a MarshalJSON that returns json.Marshal(v): the
// shape is v's.
func (a *Analyzer) shapeOfMarshaler(fd *funcDecl, seen []types.Type, unresolved *[]string) *Shape {
	var shape *Shape
	ast.Inspect(fd.decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || shape != nil {
			return shape == nil
		}
		fn, ok := typeutil.Callee(fd.pkg.TypesInfo, call).(*types.Func)
		if ok && (fn.FullName() == "encoding/json/v2.Marshal" || fn.FullName() == "encoding/json.Marshal") {
			shape = a.shapeOfType(fd.pkg.TypesInfo.TypeOf(call.Args[0]), seen, unresolved)
		}
		return true
	})
	if shape == nil {
		*unresolved = append(*unresolved, fmt.Sprintf("%s doesn't return json.Marshal(v)", fd.decl.Name.Name))
		return &Shape{Kind: "any"}
	}
	return shape
}
