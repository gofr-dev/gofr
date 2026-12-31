//go:build !gofr_nographql

package gofr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/http/middleware"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

var errWriteFailed = errors.New("write failed")

// errWriter is an http.ResponseWriter whose body writes always fail. It is a synthetic
// failure used to exercise the logging path in respondWithErrors, not a reproduction of a
// client disconnect: net/http buffers these small bodies, so a disconnect does not surface
// as a write error inside the handler.
type errWriter struct {
	header http.Header
	status int
}

func (e *errWriter) Header() http.Header { return e.header }

func (*errWriter) Write([]byte) (int, error) { return 0, errWriteFailed }

func (e *errWriter) WriteHeader(status int) { e.status = status }

// gqlManager reaches the concrete manager for the tests that drive Handle
// directly. App itself needs only the four methods on graphQLRunner, which is why
// the field is that interface -- see graphql_runner.go.
func gqlManager(t *testing.T, app *App) *graphQLManager {
	t.Helper()

	m, ok := app.graphqlManager.(*graphQLManager)
	require.True(t, ok, "expected the real GraphQL manager")

	return m
}

func setupSchema(t *testing.T, content string) string {
	t.Helper()

	tmpDir := t.TempDir()
	configDir := filepath.Join(tmpDir, "configs")
	err := os.MkdirAll(configDir, 0755)
	require.NoError(t, err)

	err = os.WriteFile(filepath.Join(configDir, "schema.graphqls"), []byte(content), 0600)
	require.NoError(t, err)

	return tmpDir
}

func TestGraphQL_Query(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")
	setupSchema(t, `type Query { hello: String }`)

	app := New()
	tmpDir := setupSchema(t, `type Query { hello: String }`)
	t.Chdir(tmpDir)

	app.GraphQLQuery("hello", func(_ *Context) (any, error) {
		return "world", nil
	})

	reqBody := `{"query": "{ hello }"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/graphql", bytes.NewBufferString(reqBody))
	req.Header.Set("Content-Type", "application/json")

	resp := httptest.NewRecorder()
	err := app.graphqlManager.buildSchema()
	require.NoError(t, err)

	gqlManager(t, app).Handle(resp, req)

	assert.Equal(t, http.StatusOK, resp.Code)

	var result struct {
		Data struct {
			Hello string `json:"hello"`
		} `json:"data"`
	}

	err = json.Unmarshal(resp.Body.Bytes(), &result)
	require.NoError(t, err)
	assert.Equal(t, "world", result.Data.Hello)
}

func TestGraphQL_Mutation(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")

	tmpDir := setupSchema(t, `type User { id: Int name: String } type Query { dummy: String }
		type Mutation { createUser(name: String): User }`)
	t.Chdir(tmpDir)

	app := New()
	app.GraphQLQuery("dummy", func(_ *Context) (any, error) { return "ok", nil })
	app.GraphQLMutation("createUser", func(c *Context) (any, error) {
		var args struct {
			Name string `json:"name"`
		}

		err := c.Bind(&args)
		if err != nil {
			return nil, err
		}

		return map[string]any{"id": 1, "name": args.Name}, nil
	})

	reqBody := `{"query": "mutation { createUser(name: \"test\") { id name } }"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/graphql", bytes.NewBufferString(reqBody))
	req.Header.Set("Content-Type", "application/json")

	resp := httptest.NewRecorder()
	err := app.graphqlManager.buildSchema()
	require.NoError(t, err)

	gqlManager(t, app).Handle(resp, req)

	assert.Equal(t, http.StatusOK, resp.Code)

	type User struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}

	var result struct {
		Data struct {
			CreateUser User `json:"createUser"`
		} `json:"data"`
	}

	err = json.Unmarshal(resp.Body.Bytes(), &result)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Data.CreateUser.ID)
	assert.Equal(t, "test", result.Data.CreateUser.Name)
}

func TestGraphQL_Playground(t *testing.T) {
	tests := []struct {
		desc         string
		appEnv       string
		expectedCode int
	}{
		{"Development Environment", "development", http.StatusOK},
		{"Production Environment", "production", http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			t.Setenv("METRICS_PORT", "0")
			t.Setenv("APP_ENV", tc.appEnv)

			tmpDir := setupSchema(t, `type Query { dummy: String }`)
			t.Chdir(tmpDir)

			app := New()
			app.GraphQLQuery("dummy", func(_ *Context) (any, error) { return "ok", nil })

			// Internal call to setup router as App.Run would do
			app.httpServerSetup()

			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/.well-known/graphql/ui", http.NoBody)
			resp := httptest.NewRecorder()

			app.httpServer.router.ServeHTTP(resp, req)

			assert.Equal(t, tc.expectedCode, resp.Code)

			if tc.expectedCode == http.StatusOK {
				assert.Contains(t, resp.Body.String(), "GoFr GraphQL Playground")
			}
		})
	}
}

func TestGraphQL_ArgumentTypes(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")

	tmpDir := setupSchema(t, `type Query { 
		user(id: Int, score: Float, isAdmin: Boolean, tags: [String]): DetailedUser 
	} 
	type DetailedUser { id: Int score: Float isAdmin: Boolean tags: [String] }`)
	t.Chdir(tmpDir)

	app := New()
	app.GraphQLQuery("user", func(c *Context) (any, error) {
		var args struct {
			ID      int      `json:"id"`
			Score   float64  `json:"score"`
			IsAdmin bool     `json:"isAdmin"`
			Tags    []string `json:"tags"`
		}

		err := c.Bind(&args)
		if err != nil {
			return nil, err
		}

		return args, nil
	})

	reqBody := `{"query": "{ user(id: 1, score: 9.5, isAdmin: true, tags: [\"a\", \"b\"]) { id score isAdmin tags } }"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/graphql", bytes.NewBufferString(reqBody))
	req.Header.Set("Content-Type", "application/json")

	resp := httptest.NewRecorder()
	err := app.graphqlManager.buildSchema()
	require.NoError(t, err)

	gqlManager(t, app).Handle(resp, req)

	assert.Equal(t, http.StatusOK, resp.Code)

	type DetailedUser struct {
		ID      int      `json:"id"`
		Score   float64  `json:"score"`
		IsAdmin bool     `json:"isAdmin"`
		Tags    []string `json:"tags"`
	}

	var result struct {
		Data struct {
			User DetailedUser `json:"user"`
		} `json:"data"`
	}

	err = json.Unmarshal(resp.Body.Bytes(), &result)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Data.User.ID)
	assert.InDelta(t, 9.5, result.Data.User.Score, 0.001)
	assert.True(t, result.Data.User.IsAdmin)
	assert.Equal(t, []string{"a", "b"}, result.Data.User.Tags)
}

func TestGraphQL_BuildFailure(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")
	// No schema file setup, should fail
	app := New()
	app.GraphQLQuery("hello", func(_ *Context) (any, error) { return "world", nil })

	err := app.graphqlManager.buildSchema()
	assert.Error(t, err)
}

func TestGraphQL_ResolverError(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")

	tmpDir := setupSchema(t, `type Query { fail: String }`)
	t.Chdir(tmpDir)

	app := New()
	app.GraphQLQuery("fail", func(_ *Context) (any, error) {
		return nil, assert.AnError
	})

	reqBody := `{"query": "{ fail }"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/graphql", bytes.NewBufferString(reqBody))
	req.Header.Set("Content-Type", "application/json")

	resp := httptest.NewRecorder()
	err := app.graphqlManager.buildSchema()
	require.NoError(t, err)

	gqlManager(t, app).Handle(resp, req)

	assert.Equal(t, http.StatusOK, resp.Code)

	var result struct {
		Data   any `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}

	err = json.Unmarshal(resp.Body.Bytes(), &result)
	require.NoError(t, err)
	assert.NotEmpty(t, result.Errors)
	assert.Contains(t, result.Errors[0].Message, assert.AnError.Error())
}

// A panicking resolver is logged exactly once, with its stack, whichever way
// HIDE_INTERNAL_ERRORS is set.
func TestGraphQL_ResolverPanicLoggedOnce(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")

	tmpDir := setupSchema(t, `type Query { boom: String }`)
	t.Chdir(tmpDir)

	var resp *httptest.ResponseRecorder

	logs := testutil.StderrOutputForFunc(func() {
		app := New()
		app.GraphQLQuery("boom", func(_ *Context) (any, error) {
			panic("resolver panic test value")
		})

		reqBody := `{"query": "{ boom }"}`
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/graphql", bytes.NewBufferString(reqBody))
		req.Header.Set("Content-Type", "application/json")

		resp = httptest.NewRecorder()
		require.NoError(t, app.graphqlManager.buildSchema())
		gqlManager(t, app).Handle(resp, req)
	})

	assert.Equal(t, http.StatusOK, resp.Code)
	assert.Equal(t, 1, bytes.Count([]byte(logs), []byte("resolver panic test value")), "panic must be logged exactly once")
}

func TestGraphQL_RequestMethods(t *testing.T) {
	params := map[string]any{"id": 1, "name": "test"}
	req := &graphQLRequest{ctx: context.Background(), params: params}

	assert.Equal(t, "1", req.Param("id"))
	assert.Equal(t, "test", req.Param("name"))
	assert.Empty(t, req.Param("invalid"))
	assert.Empty(t, req.PathParam("any"))
	assert.Empty(t, req.HostName())
	assert.Nil(t, req.Params("any"))
	assert.NotNil(t, req.Context())

	type User struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}

	var u User

	err := req.Bind(&u)
	require.NoError(t, err)
	assert.Equal(t, 1, u.ID)
	assert.Equal(t, "test", u.Name)
}

func TestGraphQL_Enums(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")

	tmpDir := setupSchema(t, `
		enum Role { ADMIN USER }
		type User { id: Int role: Role }
		type Query { user(role: Role): User }
	`)
	t.Chdir(tmpDir)

	app := New()
	app.GraphQLQuery("user", func(c *Context) (any, error) {
		var args struct {
			Role string `json:"role"`
		}

		err := c.Bind(&args)
		if err != nil {
			return nil, err
		}

		return map[string]any{"id": 1, "role": args.Role}, nil
	})

	reqBody := `{"query": "{ user(role: ADMIN) { id role } }"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/graphql", bytes.NewBufferString(reqBody))
	req.Header.Set("Content-Type", "application/json")

	resp := httptest.NewRecorder()
	err := app.graphqlManager.buildSchema()
	require.NoError(t, err)

	gqlManager(t, app).Handle(resp, req)

	assert.Equal(t, http.StatusOK, resp.Code)

	var result struct {
		Data struct {
			User struct {
				ID   int    `json:"id"`
				Role string `json:"role"`
			} `json:"user"`
		} `json:"data"`
	}

	err = json.Unmarshal(resp.Body.Bytes(), &result)
	require.NoError(t, err)
	assert.Equal(t, "ADMIN", result.Data.User.Role)
}

func TestGraphQL_OperationName(t *testing.T) {
	tmpDir := setupSchema(t, `type Query { a: String, b: String }`)
	t.Chdir(tmpDir)

	app := New()
	app.GraphQLQuery("a", func(_ *Context) (any, error) { return "valA", nil })
	app.GraphQLQuery("b", func(_ *Context) (any, error) { return "valB", nil })

	// Document with multiple named operations
	reqBody := `{"query": "query QueryA { a } query QueryB { b }", "operationName": "QueryB"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/graphql", bytes.NewBufferString(reqBody))
	req.Header.Set("Content-Type", "application/json")

	resp := httptest.NewRecorder()
	err := app.graphqlManager.buildSchema()
	require.NoError(t, err)

	gqlManager(t, app).Handle(resp, req)

	var result struct {
		Data struct {
			B string `json:"b"`
		} `json:"data"`
	}

	err = json.Unmarshal(resp.Body.Bytes(), &result)
	require.NoError(t, err)

	assert.Equal(t, "valB", result.Data.B)
}

func TestGraphQL_Variables(t *testing.T) {
	tmpDir := setupSchema(t, `type Query { user(id: Int): User } type User { id: Int }`)
	t.Chdir(tmpDir)

	app := New()
	app.GraphQLQuery("user", func(c *Context) (any, error) {
		var args struct {
			ID int `json:"id"`
		}

		err := c.Bind(&args)
		if err != nil {
			return nil, err
		}

		return args, nil
	})

	reqBody := `{"query": "query GetUser($id: Int) { user(id: $id) { id } }", "variables": {"id": 123}}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/graphql", bytes.NewBufferString(reqBody))
	req.Header.Set("Content-Type", "application/json")

	resp := httptest.NewRecorder()
	err := app.graphqlManager.buildSchema()
	require.NoError(t, err)

	gqlManager(t, app).Handle(resp, req)

	var result struct {
		Data struct {
			User struct {
				ID int `json:"id"`
			} `json:"user"`
		} `json:"data"`
	}

	err = json.Unmarshal(resp.Body.Bytes(), &result)
	require.NoError(t, err)

	assert.Equal(t, 123, result.Data.User.ID)
}

func TestGraphQL_MalformedQuery(t *testing.T) {
	tmpDir := setupSchema(t, `type Query { hello: String }`)
	t.Chdir(tmpDir)

	app := New()
	app.GraphQLQuery("hello", func(_ *Context) (any, error) { return "ok", nil })

	reqBody := `{"query": "{ malformed "}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/graphql", bytes.NewBufferString(reqBody))
	req.Header.Set("Content-Type", "application/json")

	resp := httptest.NewRecorder()
	err := app.graphqlManager.buildSchema()
	require.NoError(t, err)

	gqlManager(t, app).Handle(resp, req)

	var result struct {
		Errors []any `json:"errors"`
	}

	err = json.Unmarshal(resp.Body.Bytes(), &result)
	require.NoError(t, err)

	assert.NotEmpty(t, result.Errors)
}

func Test_respondWithErrors(t *testing.T) {
	tests := []struct {
		desc    string
		status  int
		message string
	}{
		{"internal server error", http.StatusInternalServerError, "Internal Server Error"},
		{"unsupported media type", http.StatusUnsupportedMediaType, "Content-Type must be application/json"},
		{"bad request", http.StatusBadRequest, "invalid JSON request body"},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			resp := httptest.NewRecorder()

			logs := testutil.StderrOutputForFunc(func() {
				m := &graphQLManager{container: &container.Container{Logger: logging.NewMockLogger(logging.ERROR)}}
				m.respondWithErrors(resp, tc.status, tc.message)
			})

			assert.Empty(t, logs)
			assert.Equal(t, tc.status, resp.Code)
			assert.Equal(t, "application/json", resp.Header().Get("Content-Type"))

			var body struct {
				Errors []struct {
					Message string `json:"message"`
				} `json:"errors"`
			}

			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
			require.Len(t, body.Errors, 1)
			assert.Equal(t, tc.message, body.Errors[0].Message)
		})
	}
}

func Test_respondWithErrors_WriteFailureIsLogged(t *testing.T) {
	w := &errWriter{header: http.Header{}}

	logs := testutil.StderrOutputForFunc(func() {
		m := &graphQLManager{container: &container.Container{Logger: logging.NewMockLogger(logging.ERROR)}}
		m.respondWithErrors(w, http.StatusBadRequest, "invalid JSON request body")
	})

	assert.Contains(t, logs, "error encoding GraphQL error response")
	assert.Contains(t, logs, errWriteFailed.Error())
	assert.Equal(t, http.StatusBadRequest, w.status)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
}

func TestGraphQL_RequestErrors(t *testing.T) {
	tests := []struct {
		desc        string
		contentType string
		body        string
		status      int
		message     string
	}{
		{"unsupported content type", "text/plain", `{"query": "{ hello }"}`,
			http.StatusUnsupportedMediaType, "Content-Type must be application/json"},
		{"invalid JSON body", "application/json", `{bad`,
			http.StatusBadRequest, "invalid JSON request body"},
	}

	tmpDir := setupSchema(t, `type Query { hello: String }`)
	t.Chdir(tmpDir)

	app := New()
	app.GraphQLQuery("hello", func(_ *Context) (any, error) { return "ok", nil })

	require.NoError(t, app.graphqlManager.buildSchema())

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/graphql", bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", tc.contentType)

			resp := httptest.NewRecorder()

			app.graphqlManager.GetHandler().ServeHTTP(resp, req)

			var result struct {
				Errors []struct {
					Message string `json:"message"`
				} `json:"errors"`
			}

			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &result))
			assert.Equal(t, tc.status, resp.Code)
			require.Len(t, result.Errors, 1)
			assert.Equal(t, tc.message, result.Errors[0].Message)
		})
	}
}

// TestApp_setupGraphQL_MissingSchema lives here rather than in gofr_test.go because it names
// errSchemaMissing, which graphql.go compiles out under gofr_nographql. gofr_test.go is untagged,
// so keeping it there broke `go vet -tags gofr_nographql` on the test files while the non-test
// build stayed green -- the tagged half of a package is only as covered as the file it sits in.

func TestApp_setupGraphQL_MissingSchema(t *testing.T) {
	c, mocks := container.NewMockContainer(t)
	mocks.Metrics.EXPECT().NewCounter(gomock.Any(), gomock.Any()).AnyTimes()
	mocks.Metrics.EXPECT().NewHistogram(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	logger := container.NewMockLogger(gomock.NewController(t))
	// The gomock controller fails the test unless Fatalf is called exactly once with the schema error.
	// A real Fatalf exits the process, so the route mounting that follows it is not asserted.
	logger.EXPECT().Fatalf("GraphQL build error: %v", errSchemaMissing)
	c.Logger = logger

	a := &App{
		container:      c,
		httpServer:     newHTTPServer(c, 0, middleware.Config{}),
		graphqlManager: newGraphQLManager(c),
	}

	a.setupGraphQL()
}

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
