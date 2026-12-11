//go:build !gofr_nographql

package gofr

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Input types may be referenced any number of times, by arguments, by other input types and by
// themselves (GraphQL spec, "Input Objects"). buildSchema must map every reference of an input type
// to one graphql.InputObject: graphql-go rejects two type values sharing a name with
// "Schema must contain unique named types but contains multiple types named ...".

func TestGraphQL_InputType_Reused(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")

	tests := []struct {
		desc       string
		schema     string
		register   func(app *App)
		query      string
		want       string
		wantCached int
	}{
		{
			desc: "input type used by two arguments",
			schema: `type User { id: ID name: String }
				input UserInput { name: String }
				type Query { user(id: ID!): User }
				type Mutation {
					createUser(input: UserInput!): User
					updateUser(id: ID!, input: UserInput!): User
				}`,
			register: func(app *App) {
				app.GraphQLQuery("user", func(*Context) (any, error) {
					return map[string]any{"id": "1", "name": "Ann"}, nil
				})

				save := func(c *Context) (any, error) {
					var args struct {
						Input struct {
							Name string `json:"name"`
						} `json:"input"`
					}

					err := c.Bind(&args)
					if err != nil {
						return nil, err
					}

					return map[string]any{"id": "1", "name": args.Input.Name}, nil
				}

				app.GraphQLMutation("createUser", save)
				app.GraphQLMutation("updateUser", save)
			},
			query: `{"query":"mutation { createUser(input: {name: \"Ann\"}) { id name } ` +
				`updateUser(id: \"1\", input: {name: \"Bob\"}) { name } }"}`,
			want:       `{"createUser":{"id":"1","name":"Ann"},"updateUser":{"name":"Bob"}}`,
			wantCached: 1,
		},
		{
			desc: "input type nested in two other input types",
			schema: `input Address { city: String }
				input Home { address: Address! }
				input Work { address: Address! }
				type Query { dummy: String }
				type Mutation { setHome(input: Home!): String setWork(input: Work!): String }`,
			register: func(app *App) {
				app.GraphQLQuery("dummy", func(*Context) (any, error) { return "ok", nil })

				city := func(c *Context) (any, error) {
					var args struct {
						Input struct {
							Address struct {
								City string `json:"city"`
							} `json:"address"`
						} `json:"input"`
					}

					err := c.Bind(&args)
					if err != nil {
						return nil, err
					}

					return args.Input.Address.City, nil
				}

				app.GraphQLMutation("setHome", city)
				app.GraphQLMutation("setWork", city)
			},
			query: `{"query":"mutation { setHome(input: {address: {city: \"Oslo\"}}) ` +
				`setWork(input: {address: {city: \"Tromso\"}}) }"}`,
			want:       `{"setHome":"Oslo","setWork":"Tromso"}`,
			wantCached: 3,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			t.Chdir(setupSchema(t, tc.schema))

			app := New()
			tc.register(app)

			m := gqlManager(t, app)
			require.NoError(t, m.buildSchema())
			assert.Len(t, m.inputTypeCache, tc.wantCached)

			assertServesQuery(t, app, tc.query, tc.want)
		})
	}
}

// TestGraphQL_InputType_SelfReferencing: an input type that lists itself as a field. Before input
// types are cached, mapInputType -> getCoreInputType -> getCustomInputType recurses until the
// goroutine stack overflows. That is a fatal, unrecoverable runtime error, so here the failure
// shows only as the test binary dying; the lowered limit keeps that quick and bounded instead of
// growing a ~1 GB stack first.
func TestGraphQL_InputType_SelfReferencing(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")

	prev := debug.SetMaxStack(32 << 20)
	defer debug.SetMaxStack(prev)

	t.Chdir(setupSchema(t, `input Filter { name: String and: [Filter] }
		type User { id: Int }
		type Query { users(filter: Filter): [User] }`))

	app := New()
	app.GraphQLQuery("users", func(c *Context) (any, error) {
		var args struct {
			Filter struct {
				Name string `json:"name"`
				And  []struct {
					Name string `json:"name"`
				} `json:"and"`
			} `json:"filter"`
		}

		err := c.Bind(&args)
		if err != nil {
			return nil, err
		}

		users := make([]map[string]any, len(args.Filter.And)+1)
		for i := range users {
			users[i] = map[string]any{"id": i + 1}
		}

		return users, nil
	})

	m := gqlManager(t, app)
	require.NoError(t, m.buildSchema())
	assert.Len(t, m.inputTypeCache, 1)

	assertServesQuery(t, app,
		`{"query":"{ users(filter: {name: \"a\", and: [{name: \"b\"}, {name: \"c\"}]}) { id } }"}`,
		`{"users":[{"id":1},{"id":2},{"id":3}]}`)
}

func TestGraphQL_InputType_ListAndCache(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")

	t.Chdir(setupSchema(t, `input UserInput { name: String }
		type User { name: String }
		type Query { dummy: String }
		type Mutation {
			createUsers(inputs: [UserInput]): [User]
			createRequiredUsers(inputs: [UserInput!]!): [User]
		}`))

	app := New()
	app.GraphQLQuery("dummy", func(*Context) (any, error) { return "ok", nil })

	saveMany := func(c *Context) (any, error) {
		var args struct {
			Inputs []struct {
				Name string `json:"name"`
			} `json:"inputs"`
		}

		err := c.Bind(&args)
		if err != nil {
			return nil, err
		}

		users := make([]map[string]any, len(args.Inputs))
		for i, in := range args.Inputs {
			users[i] = map[string]any{"name": in.Name}
		}

		return users, nil
	}

	app.GraphQLMutation("createUsers", saveMany)
	app.GraphQLMutation("createRequiredUsers", saveMany)

	m := gqlManager(t, app)
	require.NoError(t, m.buildSchema())
	assert.Len(t, m.inputTypeCache, 1)

	cached := m.inputTypeCache["UserInput"]
	require.NotNil(t, cached)

	require.NoError(t, m.buildSchema())
	assert.Len(t, m.inputTypeCache, 1)
	assert.Same(t, cached, m.inputTypeCache["UserInput"])

	assertServesQuery(t, app,
		`{"query":"mutation { createUsers(inputs: [{name: \"Ann\"}, {name: \"Bob\"}]) { name } `+
			`createRequiredUsers(inputs: [{name: \"Eve\"}]) { name } }"}`,
		`{"createUsers":[{"name":"Ann"},{"name":"Bob"}],"createRequiredUsers":[{"name":"Eve"}]}`)
}

// assertServesQuery posts query to the app's GraphQL handler and checks that the response carries no
// errors and that its data equals want.
func assertServesQuery(t *testing.T, app *App, query, want string) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/graphql", bytes.NewBufferString(query))
	req.Header.Set("Content-Type", "application/json")

	resp := httptest.NewRecorder()

	gqlManager(t, app).Handle(resp, req)

	assert.Equal(t, http.StatusOK, resp.Code)

	var result struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}

	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &result), resp.Body.String())
	assert.Empty(t, result.Errors)
	assert.JSONEq(t, want, string(result.Data))
}
