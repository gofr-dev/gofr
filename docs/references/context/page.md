---
description: "GoFr's ctx is injected into every handler. It carries request data plus the container of dependencies — DBs, logger, HTTP clients, and metrics — for the cycle."
nextjs:
  metadata:
    title: "GoFr Context Reference — Request Container API"
    description: "GoFr's ctx is injected into every handler. It carries request data plus the container of dependencies — DBs, logger, HTTP clients, and metrics — for the cycle."
---

# GoFr Context

GoFr context is an object injected by the GoFr handler. It contains all the request-specific data, for each
request-response cycle a new context is created. The request can be either an HTTP request, gRPC call or
a message from Pub-Sub.
GoFr Context also embeds the **_container_** which maintains all the dependencies like databases, logger, HTTP service clients,
metrics manager, etc. This reduces the complexity of the application as users don't have to maintain and keep track of
all the dependencies by themselves.

GoFr context is an extension of the Go context, providing a wrapper around the request and response providing
user access to dependencies.

# Usage

## Reading HTTP requests

`ctx.Request` can be used to access the underlying request which provides the following methods to access different
parts of the request.

- `Context()` - to access the context associated with the incoming request

```go
ctx.Request.Context()
```

- `Param(string)` - to access the query parameters present in the request, it returns the value of the key provided

```go
// Example: Request is /configs?key1=value1&key2=value2
value := ctx.Request.Param("key1")
// value = "value1"
```

- `PathParam(string)` - to retrieve the path parameters
  ```go
  // Consider the path to be /employee/{id}
  id := ctx.Request.PathParam("id")
  ```
- `Bind(any)` - to access a decoded format of the request body, the body is mapped to the interface provided

```go
// incoming request body is
// {
//    "name" : "trident",
//    "category" : "snacks"
// }

type product struct{
  Name string `json:"name"`
  Category string `json:"category"`
}

var p product
ctx.Bind(&p)
// the Bind() method will map the incoming request to variable p
```

> **Pass a pointer.** `Bind` needs the address of your variable (`&p`) so it can write into it.
> For an HTTP request, passing a value (`ctx.Bind(p)`) returns an error rather than silently
> leaving your variable untouched. Always check the returned error:
>
> ```go
> if err := ctx.Bind(&p); err != nil {
>     return nil, err
> }
> ```

The `Content-Type` header selects how the body is decoded. It is matched case-insensitively and
any parameters are ignored, so `application/json`, `Application/JSON` and
`application/json; charset=utf-8` are all treated the same.

If a request carries a body whose `Content-Type` GoFr has no decoder for — `text/plain`,
`application/xml`, or no header at all — `Bind` is a **no-op**: it returns no error and leaves
your target zeroed, and the body is discarded. Check the `Content-Type` your clients actually
send. `fetch(url, {method: "POST", body: str})` with no headers sends `text/plain`, not JSON, so
a request that looks correct can bind nothing.

- `Binding multipart-form data / urlencoded form data `
  - To bind multipart-form data or url-encoded form, we can use the Bind method similarly. The struct fields should be tagged appropriately
    to map the form fields to the struct fields. The supported content types are `multipart/form-data` and `application/x-www-form-urlencoded`

  ```go
  type Data struct {
      Name string `form:"name"`

      Compressed file.Zip `file:"upload"`

      FileHeader *multipart.FileHeader `file:"file_upload"`
  }
  ```

  - The `form` tag is used to bind non-file fields.
  - The `file` tag is used to bind file fields. If the tag is not present, the field name is used as the key.
  - Uploads larger than 32 MB are written to temporary files on disk. GoFr removes them when the handler returns, so
    a `*multipart.FileHeader` must be opened and read inside the handler, not in a goroutine that outlives it.
  - A `file.Zip` field is unzipped in memory. Each file in it must be at most 100 MB uncompressed, and all of its
    files together at most 1 GB; a larger archive makes `Bind` return an error with status `413`.
  - JSON objects in form fields can bind to structs. A numeric value such as `2` or `2.5` can bind to a `float32` or `float64` field.
    For example, set the value of the `item` form field to `{"Price":2}`.
    The value `2` binds to `Item.Price`.

    ```go
    type ProductForm struct {
        Item struct {
            Price float64
        } `form:"item"`
    }

    var form ProductForm
    if err := ctx.Bind(&form); err != nil {
        return nil, err
    }
    ```


- `Header(string)` - to read a request header, it returns the value of the key provided. The lookup is
  case-insensitive. If the header is repeated, the first value is returned, and an absent header returns an empty string.
  It is called directly on the context, like `ctx.Bind`.

```go
// Example: the request carries the header X-Tenant-ID: acme
tenant := ctx.Header("x-tenant-id")
// tenant = "acme"
```

- `Cookie(string)` - to read a request cookie by name. It returns the `*http.Cookie` (a request cookie carries
  only `Name` and `Value`), or `http.ErrNoCookie` when the cookie is not present.

```go
c, err := ctx.Cookie("session")
if err != nil {
    // http.ErrNoCookie: the cookie was not sent
    return nil, err
}

sessionID := c.Value
```

> Header and cookie values are supplied by the client. Do not trust headers such as `X-Forwarded-*` or a role
> header for authorization unless a proxy you control sets them.
>
> `Header` and `Cookie` read the incoming HTTP request. On other transports (CLI, cron, pub/sub, GraphQL resolvers
> and WebSocket handlers) `Header` returns an empty string and `Cookie` returns `http.ErrNoCookie`. A custom
> `gofr.Request` can opt in by defining `Header(string) string` and/or `Cookie(string) (*http.Cookie, error)`.
> In a gRPC handler `Header` also returns an empty string; read the incoming metadata with
> `metadata.FromIncomingContext(ctx)` instead.

- `HostName()` - to access the host name for the incoming request

```go
// for example if request is made from xyz.com
  host := ctx.Request.HostName()
  // the host would be http://xyz.com
  // Note: the protocol if not provided in the headers will be set to http by default
```

- `Params(string)` - to access all query parameters for a given key returning slice of strings.

```go
// Example: Request is /search?category=books,electronics&category=tech
values := ctx.Request.Params("category")
// values = []string{"books", "electronics", "tech"}
```


## Accessing Authentication Information

GoFr provides a helper method to access authentication details from the context.
These values are populated when the respective authentication middleware is enabled (see [HTTP Auth Middleware](https://github.com/gofr-dev/gofr/blob/0845d19181d2cc55e12c557fc9ad51adb4ab44fd/examples/using-http-auth-middleware/ReadMe.md) section).

```go
info := ctx.GetAuthInfo()
```

### Methods

* **`GetClaims()`** – Returns the JWT claims containing standard fields such as:

  * `Issuer` – identifies who issued the token.
  * `Subject` – identifies the principal that is the subject of the token.
  * `Audience` – identifies the intended recipients of the token.
  * `NotBefore` – time before which the token is not valid.
  * `IssuedAt` – time at which the token was issued.
  * `ExpirationTime` – time after which the token expires.

  **Requires:** OAuth middleware (`EnableOAuth`)

* **`GetUsername()`** – Returns the authenticated username when using Basic Authentication.

  **Requires:** Basic Auth middleware (`EnableBasicAuthWithValidator`)

* **`GetAPIKey()`** – Returns the API key used for authentication.

  **Requires:** API Key middleware (`EnableAPIKeyAuthWithValidator`)

> Note: These values will be available only if the respective authentication middleware is enabled in the application.


## Accessing dependencies

GoFr context embeds the container object which provides access to
all the injected dependencies by the users. Users can access the fields and methods provided
by the **_container_**.
