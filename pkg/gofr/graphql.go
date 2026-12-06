//go:build !gofr_nographql

package gofr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/graphql-go/graphql"
	"github.com/graphql-go/graphql/gqlerrors"
	gqlast "github.com/graphql-go/graphql/language/ast"
	gqlparser2 "github.com/graphql-go/graphql/language/parser"
	"github.com/graphql-go/graphql/language/source"
	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/internal/errhide"
)

// hiddenResolverError is what graphql-go puts in errors[].message for a resolver error that
// HIDE_INTERNAL_ERRORS hides. A type, not errors.New: the message is capitalized on purpose (it must
// equal what other transports send), which ST1005 flags in an error string.
type hiddenResolverError struct{}

func (hiddenResolverError) Error() string { return errhide.Message }

var errResolverHidden = hiddenResolverError{}

var (
	errSchemaMissing = errors.New("GraphQL schema file missing: ./configs/schema.graphqls")

	errResolverMissing = errors.New("resolver missing for field")
)

const (
	graphqlString  = "String"
	graphqlID      = "ID"
	graphqlInt     = "Int"
	graphqlFloat   = "Float"
	graphqlBoolean = "Boolean"

	graphqlQuery    = "query"
	graphqlMutation = "mutation"
	graphqlSuccess  = "success"
	graphqlError    = "error"
	graphqlUnknown  = "unknown"

	// graphqlErrorMessageKey is the key of the message in a GraphQL error object.
	graphqlErrorMessageKey = "message"
)

// GraphQLLog represents a logged GraphQL resolver execution.
type GraphQLLog struct {
	Resolver string `json:"resolver"`
	Type     string `json:"type"`
	Duration int64  `json:"duration"`
	Error    string `json:"error,omitempty"`
}

func (l *GraphQLLog) PrettyPrint(writer io.Writer) {
	opType := "GraphQL Query"
	if l.Type == graphqlMutation {
		opType = "GraphQL Mutation"
	}

	if l.Error != "" {
		fmt.Fprintf(writer, "\u001B[38;5;202m%-6s\u001B[0m %8d\u001B[38;5;8mµs\u001B[0m %s %s: %s \n",
			"FAIL", l.Duration, opType, l.Resolver, l.Error)

		return
	}

	fmt.Fprintf(writer, "\u001B[38;5;34m%-6s\u001B[0m %8d\u001B[38;5;8mµs\u001B[0m %s %s \n",
		"OK", l.Duration, opType, l.Resolver)
}

type graphQLManager struct {
	container *container.Container
	queries   map[string]Handler
	mutations map[string]Handler
	schema    graphql.Schema
	mu        sync.RWMutex
	tracer    trace.Tracer
	typeCache map[string]graphql.Output
	enumCache map[string]*graphql.Enum
}

func newGraphQLManager(c *container.Container) *graphQLManager {
	// GraphQL metrics are registered here (not in registerFrameworkMetrics) because
	// GraphQL is an opt-in feature. Metrics are only created when resolvers are registered.
	c.Metrics().NewCounter("app_graphql_operations_total", "Total number of GraphQL operations received.")
	c.Metrics().NewCounter("app_graphql_error_total", "Total number of GraphQL operations that returned an error.")
	c.Metrics().NewHistogram("app_graphql_request_duration", "Response time of GraphQL requests in seconds.",
		.001, .003, .005, .01, .02, .03, .05, .1, .2, .3, .5, .75, 1, 2, 3, 5, 10, 30) //nolint:mnd // histogram buckets

	return &graphQLManager{
		container: c,
		queries:   make(map[string]Handler),
		mutations: make(map[string]Handler),
		tracer:    otel.Tracer("gofr-graphql"),
		typeCache: make(map[string]graphql.Output),
		enumCache: make(map[string]*graphql.Enum),
	}
}

func (m *graphQLManager) RegisterQuery(name string, handler Handler) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.queries[name] = handler
}

func (m *graphQLManager) RegisterMutation(name string, handler Handler) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.mutations[name] = handler
}

func (m *graphQLManager) buildSchema() error {
	schemaContent, err := os.ReadFile("./configs/schema.graphqls")
	if err != nil {
		if os.IsNotExist(err) {
			return errSchemaMissing
		}

		return err
	}

	// Parse SDL using gqlparser
	src := &ast.Source{
		Name:  "schema.graphqls",
		Input: string(schemaContent),
	}

	gqlSchema, gqlErr := gqlparser.LoadSchema(src)
	if gqlErr != nil {
		return fmt.Errorf("failed to parse schema: %w", gqlErr)
	}

	// Bridge gqlparser AST to graphql-go Schema
	queryFields, err := m.buildFields(gqlSchema.Query, m.queries, gqlSchema)
	if err != nil {
		return err
	}

	mutationFields, err := m.buildFields(gqlSchema.Mutation, m.mutations, gqlSchema)
	if err != nil {
		return err
	}

	schemaConfig := graphql.SchemaConfig{
		Query: graphql.NewObject(graphql.ObjectConfig{
			Name:   "Query",
			Fields: queryFields,
		}),
	}

	if len(mutationFields) > 0 {
		schemaConfig.Mutation = graphql.NewObject(graphql.ObjectConfig{
			Name:   "Mutation",
			Fields: mutationFields,
		})
	}

	m.schema, err = graphql.NewSchema(schemaConfig)
	if err != nil {
		return fmt.Errorf("failed to build graphql-go schema: %w", err)
	}

	return nil
}

func (m *graphQLManager) buildFields(obj *ast.Definition, handlers map[string]Handler, schema *ast.Schema) (graphql.Fields, error) {
	fields := graphql.Fields{}

	if obj == nil {
		return fields, nil
	}

	for _, field := range obj.Fields {
		m.mu.RLock()

		handler, ok := handlers[field.Name]

		m.mu.RUnlock()

		if !ok {
			if strings.HasPrefix(field.Name, "__") {
				// Skip internal GraphQL fields like __schema, __type, etc.
				continue
			}

			return nil, fmt.Errorf("%w: %s", errResolverMissing, field.Name)
		}

		fields[field.Name] = &graphql.Field{
			Type:    m.mapType(field.Type, schema),
			Args:    m.mapArgs(field.Arguments, schema),
			Resolve: m.getResolver(field.Name, handler),
		}
	}

	return fields, nil
}

func (m *graphQLManager) mapArgs(args ast.ArgumentDefinitionList, schema *ast.Schema) graphql.FieldConfigArgument {
	res := graphql.FieldConfigArgument{}

	for _, arg := range args {
		res[arg.Name] = &graphql.ArgumentConfig{
			Type: m.mapInputType(arg.Type, schema),
		}
	}

	return res
}

func (m *graphQLManager) mapInputType(t *ast.Type, schema *ast.Schema) graphql.Input {
	var coreType graphql.Input

	coreType = m.getCoreInputType(t.Name(), schema)

	if t.Elem != nil {
		coreType = graphql.NewList(m.mapInputType(t.Elem, schema))
	}

	if t.NonNull {
		return graphql.NewNonNull(coreType)
	}

	return coreType
}

func (m *graphQLManager) getCoreInputType(name string, schema *ast.Schema) graphql.Input {
	switch name {
	case graphqlString, graphqlID:
		return graphql.String
	case graphqlInt:
		return graphql.Int
	case graphqlFloat:
		return graphql.Float
	case graphqlBoolean:
		return graphql.Boolean
	default:
		return m.getCustomInputType(name, schema)
	}
}

func (m *graphQLManager) getCustomInputType(name string, schema *ast.Schema) graphql.Input {
	def, ok := schema.Types[name]
	if ok && def.Kind == ast.InputObject {
		fields := graphql.InputObjectConfigFieldMap{}

		for _, f := range def.Fields {
			fields[f.Name] = &graphql.InputObjectFieldConfig{
				Type: m.mapInputType(f.Type, schema),
			}
		}

		return graphql.NewInputObject(graphql.InputObjectConfig{
			Name:   name,
			Fields: fields,
		})
	}

	if def != nil && def.Kind == ast.Enum {
		return m.getEnum(def)
	}

	m.container.Errorf("unsupported GraphQL input type: %s", name)

	return graphql.String // Fallback
}

func (m *graphQLManager) getEnum(def *ast.Definition) *graphql.Enum {
	if e, ok := m.enumCache[def.Name]; ok {
		return e
	}

	config := graphql.EnumConfig{
		Name:   def.Name,
		Values: graphql.EnumValueConfigMap{},
	}

	for _, val := range def.EnumValues {
		config.Values[val.Name] = &graphql.EnumValueConfig{
			Value: val.Name,
		}
	}

	e := graphql.NewEnum(config)
	m.enumCache[def.Name] = e

	return e
}

func (m *graphQLManager) mapType(t *ast.Type, schema *ast.Schema) graphql.Output {
	var coreType graphql.Output

	if t.Elem != nil {
		coreType = graphql.NewList(m.mapType(t.Elem, schema))
	} else if gqlType, ok := m.typeCache[t.Name()]; ok {
		coreType = gqlType
	} else {
		coreType = m.getCoreOutputType(t.Name(), schema)
	}

	if t.NonNull {
		return graphql.NewNonNull(coreType)
	}

	return coreType
}

func (m *graphQLManager) getCoreOutputType(name string, schema *ast.Schema) graphql.Output {
	switch name {
	case graphqlString, graphqlID:
		return graphql.String
	case graphqlInt:
		return graphql.Int
	case graphqlFloat:
		return graphql.Float
	case graphqlBoolean:
		return graphql.Boolean
	default:
		return m.getCustomOutputType(name, schema)
	}
}

func (m *graphQLManager) getCustomOutputType(name string, schema *ast.Schema) graphql.Output {
	def, ok := schema.Types[name]
	if def != nil && def.Kind == ast.Enum {
		return m.getEnum(def)
	}

	if !ok || def.Kind != ast.Object {
		m.container.Errorf("unsupported GraphQL output type: %s, defaulting to String", name)
		return graphql.String // Fallback
	}

	obj := graphql.NewObject(graphql.ObjectConfig{
		Name:   name,
		Fields: graphql.Fields{},
	})

	// Cache it immediately to avoid infinite recursion for circular references
	m.typeCache[name] = obj

	for _, f := range def.Fields {
		obj.AddFieldConfig(f.Name, &graphql.Field{
			Type: m.mapType(f.Type, schema),
		})
	}

	return obj
}

// getResolver binds a handler of type gofr.Handler to a GraphQL field.
// Arguments are accessed inside the handler via c.Bind().
func (m *graphQLManager) getResolver(name string, h Handler) graphql.FieldResolveFn {
	return func(p graphql.ResolveParams) (res any, err error) {
		ctx, span := m.tracer.Start(p.Context, "graphql-resolver-"+name)
		defer span.End()

		start := time.Now()

		gReq := &graphQLRequest{ctx: ctx, params: p.Args}
		c := newContext(noopResponder{}, gReq, m.container)

		// graphql-go recovers a resolver panic itself and sends the panic value as errors[].message.
		// With HIDE_INTERNAL_ERRORS on, recover first: log the panic and send the generic message.
		// Off, the panic reaches graphql-go unchanged.
		if errhide.Enabled() {
			defer func() {
				if r := recover(); r != nil {
					logPanic(m.container.Logger, r)

					res, err = nil, errResolverHidden
				}
			}()
		}

		res, err = h(c)
		duration := time.Since(start).Microseconds()

		resolverType := m.getResolverType(name)

		if err != nil {
			c.Error(&GraphQLLog{Resolver: name, Type: resolverType, Duration: duration, Error: err.Error()})

			// The original error is logged above; the client sees only the generic message.
			if errhide.Enabled() && errhide.Hides(err) {
				return nil, errResolverHidden
			}

			return nil, err
		}

		c.Debug(&GraphQLLog{Resolver: name, Type: resolverType, Duration: duration})

		return res, nil
	}
}

func (m *graphQLManager) getResolverType(name string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if _, ok := m.mutations[name]; ok {
		return graphqlMutation
	}

	return graphqlQuery
}

const maxRequestBodySize = 32 << 20 // 32 MB

func (m *graphQLManager) Handle(w http.ResponseWriter, r *http.Request) {
	// Standard request protection - addressing review point 6 (bypassing middleware benefits)
	// Apply body size limit (using 32MB default as per GoFr's multipart decoder)
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodySize)

	// Standard panic recovery for raw HTTP handler
	defer func() {
		if re := recover(); re != nil {
			m.container.Errorf("GraphQL Panic: %v\n%s", re, string(debug.Stack()))
			m.respondWithErrors(w, http.StatusInternalServerError, "Internal Server Error")
		}
	}()

	m.handleGraphQLRequest(w, r)
}

func (m *graphQLManager) handleGraphQLRequest(w http.ResponseWriter, r *http.Request) {
	ct := r.Header.Get("Content-Type")
	if ct != "" && !strings.HasPrefix(ct, contentTypeJSON) {
		m.respondWithErrors(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return
	}

	start := time.Now()

	req, err := m.parseGraphQLRequest(r)
	if err != nil {
		m.container.Metrics().IncrementCounter(r.Context(), "app_graphql_error_total", "operation_name", graphqlUnknown, "type", graphqlUnknown)
		m.respondWithErrors(w, http.StatusBadRequest, "invalid JSON request body")

		return
	}

	doc, valid, errs := m.parseAndValidate(req.Query)
	opName, opType := m.parseOperation(doc, valid, req.OperationName)

	ctx, span := m.tracer.Start(r.Context(), "graphql-request")
	span.SetAttributes(attribute.String("graphql.operation_name", opName), attribute.String("graphql.operation_type", opType))

	var result *graphql.Result

	defer func() {
		status := graphqlSuccess
		if result != nil && len(result.Errors) > 0 {
			status = graphqlError
		}

		m.container.Metrics().RecordHistogram(ctx, "app_graphql_request_duration",
			time.Since(start).Seconds(), "operation_name", opName, "type", opType, "status", status)
		span.End()
	}()

	m.container.Metrics().IncrementCounter(ctx, "app_graphql_operations_total", "operation_name", opName, "type", opType)

	if len(errs) > 0 {
		result = &graphql.Result{Errors: errs}
	} else {
		result = graphql.Execute(graphql.ExecuteParams{
			Schema:        m.schema,
			AST:           doc,
			OperationName: req.OperationName,
			Args:          req.Variables,
			Context:       ctx,
		})
	}

	w.Header().Set("Content-Type", contentTypeJSON)

	if len(result.Errors) > 0 {
		m.container.Metrics().IncrementCounter(ctx, "app_graphql_error_total", "operation_name", opName, "type", opType)
	}

	w.WriteHeader(http.StatusOK)

	err = json.NewEncoder(w).Encode(result)
	if err != nil {
		m.container.Errorf("error encoding GraphQL response: %v", err)
	}
}

type gqlRequest struct {
	Query         string         `json:"query"`
	OperationName string         `json:"operationName"`
	Variables     map[string]any `json:"variables"`
}

func (*graphQLManager) parseGraphQLRequest(r *http.Request) (gqlRequest, error) {
	var req gqlRequest

	err := json.NewDecoder(r.Body).Decode(&req)

	return req, err
}

// parseAndValidate does what graphql.Do does before it executes: it parses query and validates the document
// against the schema. doc is nil when the query does not parse. errs holds the parse or validation errors, and
// valid is true when there are none. It is done here so that the labels can depend on validity without
// validating twice.
func (m *graphQLManager) parseAndValidate(query string) (doc *gqlast.Document, valid bool, errs []gqlerrors.FormattedError) {
	doc, err := gqlparser2.Parse(gqlparser2.ParseParams{Source: source.NewSource(&source.Source{
		Body: []byte(query),
		Name: "GraphQL request",
	})})
	if err != nil {
		return nil, false, gqlerrors.FormatErrors(err)
	}

	res := graphql.ValidateDocument(&m.schema, doc, nil)

	return doc, res.IsValid, res.Errors
}

// parseOperation returns the operation name and type used as metric labels and span attributes. operationName
// is client input, so it is used only when the request is valid, that is, doc passes schema validation and has
// an operation of that name. For an unnamed request, the first field is used only when it is a registered query
// or mutation. Anything else is labeled unknown, so invalid or made-up names cannot create new label values.
func (m *graphQLManager) parseOperation(doc *gqlast.Document, valid bool, operationName string) (opName, opType string) {
	if doc == nil {
		return graphqlUnknown, graphqlQuery
	}

	op := findOperation(doc, operationName)
	if op == nil {
		return graphqlUnknown, graphqlQuery
	}

	opType = op.Operation

	if operationName != "" {
		if !valid {
			return graphqlUnknown, opType
		}

		return operationName, opType
	}

	return m.rootFieldName(op), opType
}

// findOperation returns the operation that a request runs: the one named operationName, or the only operation
// when no name is given. It returns nil when there is no such operation, which GraphQL rejects too.
func findOperation(doc *gqlast.Document, operationName string) *gqlast.OperationDefinition {
	var found *gqlast.OperationDefinition

	count := 0

	for _, def := range doc.Definitions {
		op, ok := def.(*gqlast.OperationDefinition)
		if !ok {
			continue
		}

		if operationName != "" && op.Name != nil && op.Name.Value == operationName {
			return op
		}

		found = op
		count++
	}

	if operationName == "" && count == 1 {
		return found
	}

	return nil
}

// rootFieldName returns the first field of op when it is a registered query or mutation, or an introspection
// field, and unknown otherwise.
func (m *graphQLManager) rootFieldName(op *gqlast.OperationDefinition) string {
	if op.SelectionSet == nil || len(op.SelectionSet.Selections) == 0 {
		return graphqlUnknown
	}

	field, ok := op.SelectionSet.Selections[0].(*gqlast.Field)
	if !ok || field.Name == nil {
		return graphqlUnknown
	}

	name := field.Name.Value

	switch name {
	case "__schema", "__type", "__typename":
		return name
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	registered := m.queries
	if op.Operation == graphqlMutation {
		registered = m.mutations
	}

	if _, ok := registered[name]; ok {
		return name
	}

	return graphqlUnknown
}

func (m *graphQLManager) respondWithErrors(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", contentTypeJSON)
	w.WriteHeader(status)

	err := json.NewEncoder(w).Encode(map[string]any{
		"errors": []map[string]any{
			{graphqlErrorMessageKey: message},
		},
	})
	if err != nil {
		m.container.Errorf("error encoding GraphQL error response: %v", err)
	}
}

func (m *graphQLManager) GetHandler() http.Handler {
	return http.HandlerFunc(m.Handle)
}

// graphQLRequest implements the gofr.Request interface for GraphQL.
type graphQLRequest struct {
	ctx    context.Context
	params map[string]any
}

func (r *graphQLRequest) Param(name string) string {
	if v, ok := r.params[name]; ok {
		return fmt.Sprintf("%v", v)
	}

	return ""
}

func (*graphQLRequest) PathParam(string) string { return "" }

func (r *graphQLRequest) Bind(v any) error {
	b, err := json.Marshal(r.params)
	if err != nil {
		return err
	}

	return json.Unmarshal(b, v)
}

func (r *graphQLRequest) Context() context.Context { return r.ctx }
func (*graphQLRequest) HostName() string           { return "" }
func (*graphQLRequest) Params(string) []string     { return nil }

const graphiqlHTML = `<!DOCTYPE html>
<html lang="en">
<head>
    <title>GoFr GraphQL Playground</title>
    <link href="https://unpkg.com/graphiql@3.0.6/graphiql.min.css" rel="stylesheet" />
</head>
<body style="margin: 0;">
    <div id="graphiql" style="height: 100vh;"></div>

    <script src="https://unpkg.com/react@18.2.0/umd/react.production.min.js" crossorigin></script>
    <script src="https://unpkg.com/react-dom@18.2.0/umd/react-dom.production.min.js" crossorigin></script>
    <script src="https://unpkg.com/graphiql@3.0.6/graphiql.min.js" crossorigin></script>

    <script>
        const fetcher = GraphiQL.createFetcher({ url: window.location.origin + '/graphql' });
        const root = ReactDOM.createRoot(document.getElementById('graphiql'));

        root.render(
            React.createElement(GraphiQL, {
                fetcher: fetcher,
                defaultVariableEditorOpen: true,
                headerEditorEnabled: true,
                shouldPersistHeaders: true
            }),
        );
    </script>
</body>
</html>`

// noopResponder is used by GraphQL resolvers. GraphQL reuses *gofr.Context (which
// requires a Responder) but handles its own response serialization — the resolver
// result is collected by the GraphQL engine and written as part of the unified
// GraphQL JSON response, not via the standard HTTP responder.
//
// It lives here rather than in responder.go because getResolver is its only user,
// and responder.go cannot carry the build tag: it also holds the exported
// Responder interface, which every build needs.
type noopResponder struct{}

func (noopResponder) Respond(_ any, _ error) {}
