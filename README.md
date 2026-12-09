# Dindenault

Dindenault provides a framework for building Connect RPC services in AWS Lambda. It offers a clean, maintainable API with a Connect-native architecture.

## Table of Contents

- [Features](#features)
- [Core Concepts](#core-concepts)
- [Security Model](#security-model)
- [Getting Started](#getting-started)
- [Working with Connect Handlers](#working-with-connect-handlers)
- [Interceptor Architecture](#interceptor-architecture)
- [Method-Level Permissions with PathInterceptors](#method-level-permissions-with-pathinterceptors)
- [Authentication with Naviga ID](#authentication-with-naviga-id)
- [Response Compression](#response-compression)
- [CORS Support](#cors-support)
- [MCP (Model Context Protocol) Support](#mcp-model-context-protocol-support)
- [Telemetry and Observability](#telemetry-and-observability)
- [Architecture Details](#architecture-details)
- [Advanced Features](#advanced-features)
- [Releasing](#releasing)
- [Contributing](#contributing)

Upgrading from an earlier version? See [MIGRATION.md](./MIGRATION.md).

## Features

- **Connect-native architecture**: Built from the ground up for Connect RPC services
- **Unified interceptor system**: Single interface for logging, tracing, auth, and more
- **Authentication and authorization**: Built-in support for Naviga ID
- **Comprehensive observability**: Integrated logging, tracing, and metrics
- **Response compression**: Native support through Connect's compression capabilities
- **MCP support**: Expose tools to AI agents (e.g. AWS Bedrock AgentCore) via the Model Context Protocol
- **Simplified deployment**: Ready for AWS Lambda environments

## Core Concepts

Dindenault provides a clean, simple API for building Connect RPC services:

### Single Service Registration Method

Use `WithService` to register all your services. This is the only service registration method you need:

```go
app := dindenault.New(logger,
    dindenault.WithService(path, handler),
)
```

### Optional CORS Configuration

Use `WithConnectRPC` when your service needs to be accessed from web browsers. For internal services, simply omit it:

```go
// Web-facing service with CORS
app := dindenault.New(logger,
    dindenault.WithConnectRPC(cors.Options{
        AllowedDomains: []string{".mycompany.com"},
    }),
    dindenault.WithService(path, handler),
)

// Internal service without CORS
app := dindenault.New(logger,
    dindenault.WithService(path, handler),
)
```

### Method-Level Permissions with PathInterceptors

Apply permissions at the RPC method level using `PathInterceptors` when creating your Connect handler:

```go
permissionConfigs := []dindenault.PathPermissionConfig{
    {PathPrefix: "/service.v1.Service/Method", Permissions: []string{"service:access"}},
}

path, handler := servicev1connect.NewServiceHandler(
    impl,
    connect.WithInterceptors(
        dindenault.AuthInterceptors(logger, imasURL),
        dindenault.PathInterceptors(logger, permissionConfigs),
    ),
)

app := dindenault.New(logger,
    dindenault.WithService(path, handler),
)
```

## Security Model

A short summary of what dindenault does — and does not — handle for you.

### What token validation checks

`AuthInterceptors`, `navigaid.HTTPMiddleware`, and `mcp.AuthMiddleware`
all validate JWTs against the IMAS JWKS endpoint. A token is accepted
only if all of the following hold:

- Signed with RSA (`RS256`/`RS384`/`RS512`) by a key published in the JWKS, matched via the `kid` header
- The token's `alg` matches the algorithm declared for that key
- Not expired — the `exp` claim is **required**; `nbf`/`iat` are honored when present
- The Naviga token type (`ntt` claim) matches (`access_token`)
- Issuer and audience match, **if** configured via `navigaid.WithExpectedIssuer` / `navigaid.WithExpectedAudience` (opt-in — enable these where possible; pass them to `AuthInterceptors` or build the JWKS for `WithMCPAuthJWKS`)

JWKS keys are cached (10 min TTL). If a refresh fails, previously
fetched keys are used and the fetch retried after 30 s, so a brief IMAS
outage does not fail all authentication. All outbound auth HTTP calls
have a 10 s timeout.

### Fail-fast philosophy

Misconfiguration fails at startup, not silently at runtime: an empty
IMAS URL panics, and app-level interceptors that cannot be applied to a
handler panic (see [Interceptor Architecture](#interceptor-architecture)).
A service that starts is a service whose auth is wired up.

The Connect auth and permission interceptors (`AuthInterceptors`,
`PathInterceptors`, `navigaid.RequirePermission`,
`navigaid.RequireUnitPermission`) check unary and streaming RPCs alike.
`navigaid.NewHTTPClient` and `mcp.NewHTTPClient` forward the caller's token
only to the scheme and host a request starts with, never across a redirect
to another host.

### What you are responsible for

- **Authorization** — authentication only proves identity. Enforce
  permissions with `PathInterceptors`, `navigaid.RequirePermission`,
  `Tool.RequiredPermissions`/`Tool.AnyPermissions` (MCP), or explicit
  checks (`dindenault.HasPermission`, `HasAnyPermission`,
  `HasPermissionInUnit`) in your handlers.
- **Unmatched paths** — `PathInterceptors`/`WithPathPermissionService`
  pass requests through when no `PathPrefix` matches. Add a catch-all
  config if every path must require a permission.
- **MCP discovery is public** — `initialize` and `tools/list` respond
  without authentication (clients need them before they have a token),
  so tool names and descriptions are visible. `tools/call` requires
  auth unless a tool is listed in `WithPublicTools`.
- **Permission scope** — org-level checks (`HasPermission`) are not
  satisfied by unit-scoped grants. Be deliberate about which scope a
  feature requires.

### Logging

Request logging redacts `Authorization`, `x-imid-token`, `Cookie`, and
`Proxy-Authorization`. HTTP 500 responses contain a generic message;
details go to the log only.

## Getting Started

### Basic Implementation

Dindenault provides a single, unified way to register services using `WithService`. This simplifies service registration and makes the API more intuitive.

```go
import (
    "github.com/navigacontentlab/dindenault"
    "connectrpc.com/connect"
)

// Apply interceptors at handler creation — this works with any
// connect-go generated handler:
path, handler := servicev1connect.NewServiceHandler(
    impl,
    connect.WithInterceptors(
        dindenault.LoggingInterceptors(logger),
        dindenault.AuthInterceptors(logger, "https://imas.example.com"),
    ),
)

app := dindenault.New(logger,
    // Register a service - this is the only service registration method
    dindenault.WithService(path, handler),
)

// Start the Lambda handler
lambda.Start(app.Handle())
```

> **Note:** App-level interceptors (`dindenault.WithInterceptors`) can only be
> applied to handlers that implement `ConnectHandlerWithInterceptor`. Standard
> connect-go generated handlers do **not** implement it — pass interceptors at
> handler creation as shown above. If app-level interceptors cannot be applied
> to a registered handler, the app panics at startup instead of silently
> running without them. Use `WithPlainService` for handlers (health checks,
> webhooks) that intentionally should not receive interceptors.

### Service Registration with Optional CORS

For web-facing services that need CORS support, use `WithConnectRPC` to add CORS configuration:

```go
app := dindenault.New(logger,
    // Optional: Add CORS support for web clients
    dindenault.WithConnectRPC(cors.Options{
        AllowedDomains: []string{".mycompany.com"},
        AllowHTTP:      false, // Require HTTPS
    }),
    
    // Register your service
    dindenault.WithService("api/", myServiceHandler),
)
```

For internal services that don't need CORS, simply omit `WithConnectRPC`.

## Working with Connect Handlers

Dindenault is designed to work seamlessly with Connect's generated handlers. All services are registered using the single `WithService` method.

### Creating Connect Handlers

When creating Connect handlers, you can apply options directly during handler creation:

```go
import (
    "connectrpc.com/connect"
    "yourpackage/servicev1connect"
)

// Create your service implementation
impl := service.NewServiceImpl()

// Create Connect handler with options applied directly
path, handler := servicev1connect.NewServiceHandler(
    impl,
    connect.WithCompressMinBytes(1024), // Compression threshold
    connect.WithInterceptors(customInterceptor),
)

// Register the handler using WithService - the only service registration method
app := dindenault.New(logger,
    dindenault.WithService(path, handler),
)
```

### Applying Compression

The recommended way to enable compression for Connect handlers is to apply it directly when creating the handler:

```go
// Apply compression when creating the handler
path, handler := servicev1connect.NewServiceHandler(
    impl,
    connect.WithCompressMinBytes(1024), // Compress responses larger than 1KB
)
```

This approach uses Connect's native compression system, which:
- Compresses responses based on the client's `Accept-Encoding` header
- Only compresses responses larger than the specified threshold
- Properly handles content negotiation and all compression headers

### Compressing Every Response

`WithCompression` gzips responses at the Lambda adapter, for every
registration: Connect, MCP and plain HTTP handlers. A large MCP
`tools/list` or `resources/read` response shrinks five- to tenfold, which
keeps it well under the 6 MB Lambda response limit even after base64.

```go
app := dindenault.New(logger,
    dindenault.WithCompression(0), // 0: DefaultCompressMinSize (1 KB)
    dindenault.WithMCP("/mcp", tools...),
)
```

A response is compressed only when the client sends
`Accept-Encoding: gzip`, the body is text-like (text/*, JSON, JavaScript,
XML, SVG) and at least the minimum size, and gzip makes it smaller. A
response that already has a `Content-Encoding` (for example from
`connect.WithCompressMinBytes`) is left alone, as are gRPC, Connect
streaming and binary protobuf. Leave it off when CloudFront or API Gateway
in front of the function already compresses.

### Combining Security and Compression

For handlers requiring both security features and compression:

```go
// Create permission configurations
permissionConfigs := []dindenault.PathPermissionConfig{
    {PathPrefix: "/service.v1.Service/SecureMethod", Permissions: []string{"service:access"}},
}

// Create handler with compression and interceptors
path, handler := servicev1connect.NewServiceHandler(
    impl,
    connect.WithCompressMinBytes(1024),
    connect.WithInterceptors(
        dindenault.AuthInterceptors(logger, "https://imas.example.com"),
        dindenault.PathInterceptors(logger, permissionConfigs),
    ),
)

// Register using WithService
app := dindenault.New(logger,
    dindenault.WithService(path, handler),
)
```

### Creating Handlers with Multiple Options

For more complex configurations, you can combine multiple options:

```go
// Create permission configurations
permissionConfigs := []dindenault.PathPermissionConfig{
    {PathPrefix: "/service.v1.Service/SecureMethod", Permissions: []string{"service:access"}},
}

// Create Connect handler with multiple options
path, handler := servicev1connect.NewServiceHandler(
    impl,
    connect.WithCompressMinBytes(1024),
    connect.WithInterceptors(
        dindenault.AuthInterceptors(logger, "https://imas.example.com"),
        dindenault.PathInterceptors(logger, permissionConfigs),
        yourCustomInterceptor,
        anotherInterceptor,
    ),
    connect.WithCodec(connect.NewJSONCodec()),
)

// Register using WithService
app := dindenault.New(logger,
    dindenault.WithService(path, handler),
)
```

## Interceptor Architecture

Dindenault's architecture is built around Connect interceptors. All cross-cutting concerns are implemented using interceptors, providing a consistent approach to logging, tracing, authentication, and more.

### Available Interceptors

- **`LoggingInterceptors(logger)`**: Adds request logging with timing information
- **`TelemetryInterceptor(logger, provider, opts)`**: Adds optional telemetry (see [Telemetry](#telemetry-and-observability))
- **`AuthInterceptors(logger, imasURL)`**: Adds Naviga ID authentication
- **`PathInterceptors(logger, configs)`**: Adds method-level permission checks

CORS is not an interceptor — it is HTTP middleware applied by
[`WithConnectRPC`](#cors-support).

For AWS X-Ray tracing, use the [`xray` submodule](./xray/README.md):

```go
import xrayprovider "github.com/navigacontentlab/dindenault/xray"

provider := xrayprovider.New()
```

### Using Interceptors

Pass interceptors at handler creation with `connect.WithInterceptors`:

```go
path, handler := servicev1connect.NewServiceHandler(
    impl,
    connect.WithInterceptors(
        dindenault.LoggingInterceptors(logger),
        dindenault.TelemetryInterceptor(logger, provider, telemetryOpts),
        dindenault.AuthInterceptors(logger, "https://imas.example.com"),
    ),
)
```

The app-level `dindenault.WithInterceptors` option only works with handlers
that implement `ConnectHandlerWithInterceptor`; the app refuses to start
(panics) if it cannot apply the configured interceptors to a handler.

### Global vs. Handler-Specific Interceptors

You can apply interceptors at two levels:

1. **Handler-specific interceptors** (recommended) applied when creating the handler:
   ```go
   path, handler := servicev1connect.NewServiceHandler(
       impl,
       connect.WithInterceptors(
           dindenault.LoggingInterceptors(logger),
           dindenault.AuthInterceptors(logger, imasURL),
       ),
   )
   ```

2. **App-level interceptors** via `dindenault.WithInterceptors`. These only
   work for handlers that implement `ConnectHandlerWithInterceptor` —
   standard connect-go generated handlers do **not**. If the app cannot
   apply configured interceptors to a registered handler it panics at
   startup rather than silently running without them. Use
   `WithPlainService` for handlers that intentionally should not receive
   interceptors.

### Interceptor Chaining

The `AuthInterceptors` function creates a chain of interceptors:
1. Base authentication interceptor
2. "authenticated" permission check

This ensures that authentication is always validated before permissions.

## Method-Level Permissions with PathInterceptors

For fine-grained permission control at the RPC method level, use `PathInterceptors`. This is the recommended and only approach for applying permissions to your services.

### Basic Usage

```go
import (
    "github.com/navigacontentlab/dindenault"
    "connectrpc.com/connect"
)

// Define permission requirements for specific RPC methods
permissionConfigs := []dindenault.PathPermissionConfig{
    {
        PathPrefix:  "/service.v1.ServiceName/UploadDocument",
        Permissions: []string{"document:write"},
    },
    {
        PathPrefix:  "/service.v1.ServiceName/SearchDocuments",
        Permissions: []string{"document:read"},
    },
    {
        PathPrefix:  "/service.v1.ServiceName/DeleteDocument",
        Permissions: []string{"document:delete"},
    },
}

// Create handler with authentication and path-based permissions
path, handler := servicev1connect.NewServiceHandler(
    impl,
    connect.WithInterceptors(
        dindenault.AuthInterceptors(logger, "https://imas.example.com"),
        dindenault.PathInterceptors(logger, permissionConfigs),
    ),
)

// Register with dindenault using the single service registration method
app := dindenault.New(logger,
    dindenault.WithService(path, handler),
)
```

### How PathInterceptors Work

`PathInterceptors` checks the RPC method path against configured prefixes and enforces the specified permissions:

1. **Path Matching**: When a request comes in, the interceptor checks if the method path starts with any configured `PathPrefix`
2. **Permission Checking**: If a match is found, it verifies the authenticated user has all `Permissions` and at least one of `AnyPermissions`
3. **Pass-through**: If no match is found, the request proceeds without additional permission checks

### PathPermissionConfig Structure

```go
type PathPermissionConfig struct {
    // PathPrefix is the RPC method path prefix to match
    // Example: "/service.v1.ServiceName/MethodName"
    PathPrefix string
    
    // Permissions are the organization-level permissions required
    // All permissions must be present for the request to succeed
    Permissions []string

    // AnyPermissions are organization-level permissions of which at
    // least one must be present (OR). Combined with Permissions,
    // both conditions must hold.
    AnyPermissions []string
}
```

Allow a method for users with either of several permissions:

```go
{PathPrefix: "/api.v1.Public/Search", AnyPermissions: []string{"api:read", "api:admin"}},
```

### Complete Example with Multiple Services

Here's a complete example showing how to register multiple services with different permission requirements:

```go
// Service 1: Public API with read-only access
publicPermissions := []dindenault.PathPermissionConfig{
    {PathPrefix: "/api.v1.Public/Search", Permissions: []string{"api:read"}},
    {PathPrefix: "/api.v1.Public/GetDetails", Permissions: []string{"api:read"}},
}

publicPath, publicHandler := apiv1connect.NewPublicServiceHandler(
    publicImpl,
    connect.WithInterceptors(
        dindenault.AuthInterceptors(logger, imasURL),
        dindenault.PathInterceptors(logger, publicPermissions),
    ),
)

// Service 2: Admin API with write access
adminPermissions := []dindenault.PathPermissionConfig{
    {PathPrefix: "/api.v1.Admin/CreateUser", Permissions: []string{"admin:write", "user:create"}},
    {PathPrefix: "/api.v1.Admin/DeleteUser", Permissions: []string{"admin:write", "user:delete"}},
    {PathPrefix: "/api.v1.Admin/ViewAuditLog", Permissions: []string{"admin:read", "audit:view"}},
}

adminPath, adminHandler := apiv1connect.NewAdminServiceHandler(
    adminImpl,
    connect.WithInterceptors(
        dindenault.AuthInterceptors(logger, imasURL),
        dindenault.PathInterceptors(logger, adminPermissions),
    ),
)

// Register both services using WithService
app := dindenault.New(logger,
    dindenault.WithService(publicPath, publicHandler),
    dindenault.WithService(adminPath, adminHandler),
)
```

### Benefits of PathInterceptors

- **Method-level granularity**: Different permissions for different RPC methods
- **Multiple permission requirements**: Require multiple permissions for a single method
- **Clearer intent**: Permission configuration is explicit and visible
- **Standard Connect pattern**: Uses Connect's native interceptor system
- **Better testability**: Interceptors can be tested independently

### Advanced: Combining with Other Interceptors

PathInterceptors work seamlessly with other interceptors:

```go
path, handler := servicev1connect.NewServiceHandler(
    impl,
    connect.WithInterceptors(
        dindenault.LoggingInterceptors(logger),           // Log all requests
        dindenault.AuthInterceptors(logger, imasURL),     // Authenticate users
        dindenault.PathInterceptors(logger, permissions), // Check permissions
        customRateLimitInterceptor,                       // Custom logic
    ),
)
```

Interceptors are executed in order, so place `AuthInterceptors` before `PathInterceptors` to ensure authentication happens first.

## Authentication with Naviga ID

Dindenault provides built-in support for Naviga ID authentication with several integration options.

### Basic Authentication

The simplest approach is using `AuthInterceptors` at handler creation:

```go
path, handler := servicev1connect.NewServiceHandler(
    impl,
    connect.WithInterceptors(
        dindenault.AuthInterceptors(logger, "https://imas.example.com"),
    ),
)

app := dindenault.New(logger,
    dindenault.WithService(path, handler),
)
```

For plain (non-Connect) HTTP handlers, use `navigaid.HTTPMiddleware`:

```go
jwks := navigaid.NewJWKS(navigaid.ImasJWKSEndpoint("https://imas.example.com"))

app := dindenault.New(logger,
    dindenault.WithPlainService("/webhook", navigaid.HTTPMiddleware(logger, jwks, webhookHandler)),
)
```

### Combining Authentication and Permissions

Combine authentication with permission checks by stacking interceptors
at handler creation. Order matters — authentication must run first:

```go
path, handler := servicev1connect.NewServiceHandler(
    impl,
    connect.WithInterceptors(
        dindenault.AuthInterceptors(logger, imasURL),
        navigaid.RequirePermission(logger, "my:permission"),
        navigaid.RequireUnitPermission(logger, "news", "article:publish"),
    ),
)

app := dindenault.New(logger,
    dindenault.WithService(path, handler),
)
```

For method-level granularity, use [`PathInterceptors`](#method-level-permissions-with-pathinterceptors)
instead of `RequirePermission`.

### Accessing Authentication in Services

Once authenticated, you can access the authentication information in your service using several convenient methods:

#### Using Convenience Helper Functions (Recommended)

```go
import "github.com/navigacontentlab/dindenault"

func (s *Service) YourMethod(ctx context.Context, req *connect.Request<api.YourRequest>) (*connect.Response<api.YourResponse>, error) {
    // Get organization directly
    organization := dindenault.OrganizationFromContext(ctx)
    if organization == "" {
        return nil, connect.NewError(connect.CodeUnauthenticated, fmt.Errorf("not authenticated"))
    }
    
    // Get user information
    givenName, familyName := dindenault.UserFromContext(ctx)
    email := dindenault.EmailFromContext(ctx)
    
    // Check permissions
    if !dindenault.HasPermission(ctx, "service:access") {
        return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("permission denied"))
    }
    
    // Continue with your implementation
    // ...
}
```

#### Using AuthorizeWithDetails for Permission Check and User Details

```go
import "github.com/navigacontentlab/dindenault"

func (s *Service) YourMethod(ctx context.Context, req *connect.Request<api.YourRequest>) (*connect.Response<api.YourResponse>, error) {
    // Get auth details and check permission in one call
    authResult, err := dindenault.AuthorizeWithDetails(ctx, "service:access") 
    if err != nil {
        return nil, err // Error is already properly formatted with connect.NewError
    }
    
    // Now you have access to all user details
    organization := authResult.Organization
    userFullName := fmt.Sprintf("%s %s", authResult.GivenName, authResult.FamilyName)
    email := authResult.Email
    userId := authResult.UserID
    
    // Access permissions and groups if needed
    userPermissions := authResult.Permissions
    userGroups := authResult.Groups
    
    // Log access for auditing
    s.logger.Info("Access granted",
        "user", userFullName,
        "userId", userId,
        "organization", organization)
    
    // Continue with your implementation
    // ...
}
```

#### Using GetAuthResultFromContext Without Permission Check

```go
import "github.com/navigacontentlab/dindenault"

func (s *Service) YourMethod(ctx context.Context, req *connect.Request<api.YourRequest>) (*connect.Response<api.YourResponse>, error) {
    // Get auth details without permission check
    authResult, err := dindenault.GetAuthResultFromContext(ctx)
    if err != nil {
        return nil, connect.NewError(connect.CodeUnauthenticated, err)
    }
    
    // Use auth details
    organization := authResult.Organization
    userFullName := fmt.Sprintf("%s %s", authResult.GivenName, authResult.FamilyName)
    
    // Continue with your implementation
    // ...
}
```

#### Using Raw navigaid Access (Legacy Method)

For more advanced scenarios or legacy code, you can still access the raw authentication data:

```go
import "github.com/navigacontentlab/dindenault/navigaid"

func (s *Service) YourMethod(ctx context.Context, req *connect.Request<api.YourRequest>) (*connect.Response<api.YourResponse>, error) {
    // Get authentication info
    authInfo, err := navigaid.GetAuth(ctx)
    if err != nil {
        return nil, connect.NewError(connect.CodeUnauthenticated, err)
    }
    
    // Access claims
    org := authInfo.Claims.Org
    userEmail := authInfo.Claims.Userinfo.Email
    userId := authInfo.Claims.Subject
    
    // Continue with your implementation
    // ...
}
```

## Response Compression

Dindenault enables response compression through Connect's native compression capabilities. 

### Recommended Approach

The recommended way to enable compression is to apply it directly when creating the Connect handler:

```go
// Create handler with compression enabled
path, handler := servicev1connect.NewServiceHandler(
    impl,
    connect.WithCompressMinBytes(1024), // 1KB threshold
)

// Register using WithService
app := dindenault.New(logger,
    dindenault.WithService(path, handler),
)
```

This approach uses Connect's built-in compression system which:
- Automatically handles content negotiation via the `Accept-Encoding` header
- Only compresses responses larger than the specified threshold
- Supports multiple compression algorithms (gzip, deflate, br)
- Properly manages all compression-related headers

### Testing Compression with HTTP Clients

To test compression with an HTTP client like Postman:
1. Add a header: `Accept-Encoding: gzip, deflate, br`
2. Send a request that would generate a response larger than your threshold
3. Check the response headers for `Content-Encoding: gzip` (or other algorithm)

## CORS Support

CORS support is optional and provided through the `WithConnectRPC` function. Use this when your service needs to be accessed from web browsers:

```go
// Add CORS support for all Connect RPC services
app := dindenault.New(logger,
    dindenault.WithConnectRPC(cors.Options{
        AllowedDomains: []string{".navigacloud.com", ".infomaker.io"},
        AllowHTTP:      false, // Require HTTPS for security
    }),
    dindenault.WithService("api/", myServiceHandler),
)
```

For internal services that don't need CORS (e.g., backend-to-backend communication), simply omit `WithConnectRPC`:

```go
// Internal service without CORS
app := dindenault.New(logger,
    dindenault.WithService("api/", myServiceHandler),
)
```

When enabled, `WithConnectRPC` wraps every registered handler in an
HTTP-level CORS middleware that automatically:
1. Adds CORS headers to all responses (including error responses)
2. Answers OPTIONS preflight requests (`204 No Content`) before they reach your handler
3. Validates origins against the allowed list
4. Uses Connect RPC appropriate headers and methods

Requests without an `Origin` header, or from origins that are not
allowed, are passed through without CORS headers — the browser then
blocks the cross-origin read.

### Configuration Options

The `cors.Options` struct provides the following configuration:

```go
type Options struct {
    AllowedDomains []string // Domain suffixes or "*" for all origins
    AllowHTTP      bool     // Allow HTTP origins (for development)
}
```

### Usage Examples

#### Production Configuration (HTTPS Only)

```go
app := dindenault.New(logger,
    dindenault.WithConnectRPC(cors.Options{
        AllowedDomains: []string{".mycompany.com", ".myapp.io"},
        AllowHTTP:      false, // HTTPS only for security
    }),
)
```

#### Development Configuration (Allow HTTP)

```go
app := dindenault.New(logger,
    dindenault.WithConnectRPC(cors.Options{
        AllowedDomains: []string{"localhost", ".dev.myapp.com"},
        AllowHTTP:      true, // Allow HTTP for local development
    }),
)
```

#### Allow All Origins (Not Recommended for Production)

```go
app := dindenault.New(logger,
    dindenault.WithConnectRPC(cors.Options{
        AllowedDomains: []string{"*"}, // Allow all origins
        AllowHTTP:      true,
    }),
)
```

#### Multiple Domain Configuration

```go
app := dindenault.New(logger,
    dindenault.WithConnectRPC(cors.Options{
        AllowedDomains: []string{
            ".navigacloud.com",    // All subdomains of navigacloud.com
            ".infomaker.io",       // All subdomains of infomaker.io
            "app.example.com",     // Specific domain
        },
        AllowHTTP: false,
    }),
)
```

### CORS Headers

When CORS is enabled, the following headers are automatically added for
allowed origins:

- `Access-Control-Allow-Origin`: The validated origin from the request
- `Access-Control-Allow-Methods`: `POST, GET, OPTIONS`
- `Access-Control-Allow-Headers`: `Content-Type, Accept, Connect-Protocol-Version, Connect-Timeout-Ms, Authorization, X-Requested-With`
- `Access-Control-Allow-Credentials`: `true` — **omitted** when `AllowedDomains` contains `"*"`, since reflecting arbitrary origins with credentials would disable the browser's same-origin protections
- `Access-Control-Max-Age`: `86400` (24 hours, for preflight requests)
- `Vary: Origin`

### Domain Matching Rules

The `Origin` header is parsed as a URL and its hostname is matched on
label boundaries:

- **Domain + subdomains**: `"example.com"` (with or without a leading dot) matches `https://example.com` and `https://app.example.com`, but never `https://evilexample.com`
- **Wildcard**: `"*"` matches any origin (credentials are disabled; use with caution)
- **Protocol**: HTTP origins are only allowed when `AllowHTTP: true`; only `http`/`https` schemes are accepted
- **Ports**: ignored — `https://app.example.com:8443` matches `"example.com"`

## MCP (Model Context Protocol) Support

Dindenault includes a built-in stateless MCP server that lets AI agents such as AWS Bedrock AgentCore discover and call your Lambda's business logic as tools.

The implementation uses the **MCP Streamable HTTP transport** (JSON-RPC 2.0 over plain HTTP POST), which requires no SSE or persistent connections and maps naturally to the Lambda execution model.

### How It Works

A POST to your MCP endpoint carries a JSON-RPC 2.0 request. The server handles three methods:

- `initialize` — returns server info and capabilities
- `tools/list` — returns the list of available tools and their JSON schemas
- `tools/call` — invokes a tool by name and returns the result

### Registering an MCP Endpoint

Use `WithMCP` to mount an MCP server at any path alongside your existing Connect RPC services:

```go
import (
    "context"
    "encoding/json"

    "github.com/navigacontentlab/dindenault"
    "github.com/navigacontentlab/dindenault/mcp"
)

app := dindenault.New(logger,
    dindenault.WithService(connectPath, connectHandler), // existing Connect RPC
    dindenault.WithMCP("/mcp",
        mcp.Tool{
            Name:        "search_articles",
            Description: "Search articles in the content archive by free-text query",
            InputSchema: json.RawMessage(`{
                "type": "object",
                "properties": {
                    "query": {"type": "string", "description": "Free-text search query"},
                    "limit": {"type": "integer", "default": 10}
                },
                "required": ["query"]
            }`),
            Handler: func(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
                token := mcp.AuthorizationFromContext(ctx) // forward JWT downstream
                var args struct {
                    Query string `json:"query"`
                    Limit int    `json:"limit"`
                }
                if err := json.Unmarshal(input, &args); err != nil {
                    return nil, err
                }
                // ... call your service
                return json.Marshal(map[string]any{"results": results})
            },
        },
    ),
)

lambda.Start(app.Handle())
```

### Tool Definition

```go
type Tool struct {
    Name                string          // Tool identifier shown to the AI model
    Description         string          // Explains what the tool does — shown to the model
    InputSchema         json.RawMessage // JSON Schema for the arguments (optional)
    RequiredPermissions []string        // Org-level permissions required to call the tool (optional)
    Annotations         *ToolAnnotations // Behavior hints sent in tools/list (optional)
    Handler             ToolHandler     // func(ctx, json.RawMessage) (json.RawMessage, error)
}
```

If `InputSchema` is `nil`, the server defaults to `{"type":"object","properties":{}}`.

`Annotations` carries the MCP spec's tool hints (`title`, `readOnlyHint`,
`destructiveHint`, `idempotentHint`, `openWorldHint`). Clients such as
ChatGPT and VS Code skip their confirmation prompt for tools marked
read-only. Use `mcp.ReadOnly()` for the common case:

```go
mcp.Tool{
    Name:        "search",
    Description: "Search content",
    Annotations: mcp.ReadOnly(),
    Handler:     search,
}
```

Annotations are hints for the client's UX, not an authorization mechanism.

### Per-Tool Authorization

`RequiredPermissions` enforces organization-level permissions per tool.
The check runs against the validated claims that `mcp.AuthMiddleware`
(used by `WithMCPAuth`) places in the context:

```go
mcp.Tool{
    Name:                "write_document",
    Description:         "Create or update a document",
    RequiredPermissions: []string{"content:write"},
    Handler:             writeDocument,
}
```

Calls without validated auth information, or from callers missing any of
the listed permissions, are rejected with a JSON-RPC error before the
handler runs. A tool with `RequiredPermissions` therefore cannot be
exposed unauthenticated by accident. Tools without `RequiredPermissions`
are responsible for their own authorization (e.g. via
`navigaid.GetAuth` or `dindenault.HasPermission`).

### Authentication Pass-Through

The `Authorization` header from the incoming HTTP request is propagated to every tool handler via the context. Use `mcp.AuthorizationFromContext` to retrieve it:

```go
func myHandler(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
    token := mcp.AuthorizationFromContext(ctx) // "Bearer eyJ..."
    // Forward token to downstream APIs
}
```

If no raw header was captured, the function reconstructs the bearer
token from validated auth information in the context (set by
`mcp.AuthMiddleware`, `navigaid.HTTPMiddleware`, or a navigaid Connect
interceptor) — so it works with any of dindenault's authentication
entry points. `mcp.NewHTTPClient(ctx, base)` gives you an `http.Client`
that forwards the token — and the correlation headers — automatically.

### MCP Clients That Log In Themselves

By default `AuthMiddleware` lets `initialize`, `notifications/initialized` and `tools/list` through without a token, and answers a rejected call with a bare 401. That suits agents that are handed a token up front, such as AgentCore. MCP clients that log the user in themselves (Claude, VS Code, Gemini CLI) need what the MCP authorization spec asks for: a 401 on every request without a valid token, `initialize` included, with a challenge that points at the protected resource metadata (RFC 9728). Turn that on with `mcp.WithChallenge`:

```go
dindenault.WithMCPAuth("/mcp", logger, imasURL, []mcp.AuthOption{
    mcp.WithChallenge(func(r *http.Request) string {
        return "https://" + r.Host + "/.well-known/oauth-protected-resource"
    }),
}, tools...)
```

```
HTTP/1.1 401 Unauthorized
WWW-Authenticate: Bearer resource_metadata="https://…/.well-known/oauth-protected-resource"
```

A token that was sent but refused adds `error="invalid_token"`. Serving the metadata and the authorization server is up to the service. Tools exempted with `WithPublicTools` stay public. Only rejected `tools/call` requests are audited, so the 401 every client gets when it first connects does not fill the audit log.

`mcp.WithClaimsCheck` adds a rule after the signature check, for example that a token must belong to the organisation in the hostname. A refusal is answered like an invalid token:

```go
mcp.WithClaimsCheck(func(r *http.Request, claims navigaid.Claims) error {
    if org := orgFromHost(r.Host); org != "" && !strings.EqualFold(claims.Org, org) {
        return fmt.Errorf("token for %q on %q's address", claims.Org, org)
    }

    return nil
})
```

### Audit Events and Correlation

Every `tools/call` writes one structured audit event, on by default — no
code change beyond upgrading. It records who called which tool, as part of
which workflow, and what came of it:

```json
{"event":"mcp_tool_call","audit_version":1,"time":"2026-09-30T08:12:03.41Z",
 "service":"NavigaEditorialMCP-dev","tool":"write_document","read_only":false,
 "outcome":"ok","org":"acme","sub":"8f3c…","correlation_id":"<chat>",
 "turn_id":"<prompt>","duration_ms":412,"args_sha256":"9b1f…",
 "args_bytes":5120,"result_bytes":230}
```

- `outcome` is `ok`, `tool_error`, `denied` (missing `RequiredPermissions`),
  `unauthenticated` (rejected by `AuthMiddleware` — audited too, since failed
  calls are what security teams alert on), `unknown_tool` or `invalid_params`.
- Tool arguments and results are **never** recorded — they are customer
  content. `args_sha256` fingerprints the arguments so a call can be matched
  against a known input.
- `service` is the `NewServer` name (or the `Name` from `WithMCPServerInfo`),
  or `AWS_LAMBDA_FUNCTION_NAME` when the server uses the default name (as
  `WithMCP`/`WithMCPAuth` do).
- Events go to `mcp.DefaultAuditSink`: one JSON line on stdout, written
  **regardless of the service's log level**, so a service at `LOG_LEVEL=warn`
  still leaves an audit trail. In Lambda that is the function's CloudWatch log
  group; select them with the filter `{ $.event = "mcp_tool_call" }`.
- `audit_version` is bumped only when a field changes meaning or is removed.

Correlation: callers such as an agent send `X-Correlation-Id` (the whole
workflow, e.g. a chat), `X-Turn-Id` (one step, e.g. a prompt) and W3C
`traceparent`. MCP clients that propagate OpenTelemetry context the MCP way
(e.g. Strands' `MCPClient`) send `traceparent` per call in the tools/call
`params._meta` instead of a header; that is used when no header is present.
They are copied into the audit event, available to handlers
via `mcp.CorrelationFromContext(ctx)`, and forwarded by
`mcp.NewHTTPClient(ctx, base)` on downstream calls, so the next service can
log the same ids. Values are capped at 128 characters.

To send events elsewhere or turn auditing off, build the server yourself:

```go
server := mcp.NewServer("my-service", "2.1.0", tools...).
    WithAuditSink(mySink)           // or mcp.DisableAudit
app := dindenault.New(logger,
    dindenault.WithService("/mcp", mcp.AuthMiddleware(logger, jwks, server)),
)
```

`AuthMiddleware` uses the wrapped server's sink for the calls it rejects
(override with `mcp.WithAuthAuditSink`).

### Tool Errors

When a handler returns an error, the MCP server returns a successful JSON-RPC response with `isError: true` in the result (per MCP spec). This lets the AI model observe the error and decide how to proceed, rather than treating it as a protocol-level failure.

### Asking the User (Elicitation)

In the stateless `2026-07-28` revision a server no longer sends the client requests of its own. A tool that needs an answer from the user answers `tools/call` with an `InputRequiredResult` (`resultType: "input_required"`, the questions in `inputRequests`, an opaque `requestState`), and the client asks the user and calls the tool again with `inputResponses` and the same `requestState` ([Multi Round-Trip Requests](https://modelcontextprotocol.io/specification/2026-07-28/basic/patterns/mrtr)). The server keeps nothing between the two calls.

Turn it on with a signing key, then return `mcp.RequireInput` from a handler:

```go
app := dindenault.New(logger,
    dindenault.WithMCPInputRequired(stateKey, 10*time.Minute), // ≥ 32 secret bytes, same on every instance
    dindenault.WithMCPAuth("/mcp", logger, imasURL, nil, tools...),
)

func handler(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
    in := mcp.InputFromContext(ctx)
    if !in.CanElicit() {
        return nil, ErrNeedsApproval // what the tool did before: no client to ask
    }

    if !in.Retry() {
        return nil, mcp.RequireInput(myState{IDs: ids}, map[string]mcp.Elicitation{
            "approve": {
                Message:         "Unpublish these 3 articles?",
                RequestedSchema: json.RawMessage(`{"type":"object","properties":{"approved":{"type":"array","items":{"type":"string","enum":["a","b","c"]}}}}`),
            },
        })
    }

    var st myState
    _ = in.State(&st)                    // what RequireInput was given, verified
    answer, ok := in.Elicited("approve") // the user's answer: Action accept/decline/cancel, Content
    // ...
}
```

- **Only for clients that can answer.** `CanElicit` is true only on a `2026-07-28` request whose `_meta["io.modelcontextprotocol/clientCapabilities"]` declares `elicitation` with form mode (`{}` or `{"form":{}}`; `{"url":{}}` alone does not count), and only when the server has a key. Clients of the initialize-based revisions never get it. A handler that returns `RequireInput` anyway gets `mcp.ErrInputNotSupported` as its tool error, so the server never sends a request the client did not declare.
- **The state cannot be forged.** `requestState` is the handler's state plus the tool name, a digest of the arguments (key order and whitespace do not matter), the caller's org and subject, and an expiry, signed with HMAC-SHA256. A retry whose state was changed, has expired, comes from another caller or carries other arguments is refused with `-32602` (HTTP 400) and audited as `invalid_params`; so is a `requestState` sent to a server without a key. The state is signed, not encrypted: put ids in it, not secrets.
- **Not single-use.** As the spec warns, signing bounds replay but does not stop a client from sending the same answer twice within the TTL. A tool whose effect must happen at most once has to check that itself (for example by comparing revisions it put in the state).
- Asking is audited as `input_required`; the retry is audited like any call.
- Only form-mode `elicitation/create` is offered; sampling and roots are not.

### Protocol Version Negotiation

`initialize` negotiates the MCP protocol version as the spec's lifecycle describes. The server speaks `2025-11-25`, `2025-06-18` and `2025-03-26`, and answers with the version the client asks for when it is one of those. For anything else it answers with the newest supported version that is not newer than the request: a client from the future gets `2025-11-25`, one in between gets the older neighbour. A client older than all three (`2024-11-05`), or one that sends no usable version, gets `2025-03-26` — what the server always answered before it negotiated.

This matters for registries and other clients that read `serverInfo` according to the negotiated version: `description` only exists in `2025-11-25`.

What the server does **not** do, and the `2025-06-18`/`2025-11-25` transport specs ask of servers: it does not validate the `Origin` header (spec: respond `403` when present and invalid) and it does not check `MCP-Protocol-Version` on later requests (spec: respond `400` when invalid or unsupported). Neither matters for a server behind Bearer-token authentication that only browsers on your own origins would call, but they are open compliance items.

### Custom Server Name and Version

`WithMCP` and `WithMCPAuth` report the name `"dindenault"` and version `"1.0.0"` by default. That is what MCP clients and registries (for example AWS Agent Registry) show for your service, so set your own with `WithMCPServerInfo`. It works before or after `WithMCP`/`WithMCPAuth`, only non-empty fields are applied, and `Description` and `Title` are sent only when set:

```go
app := dindenault.New(logger,
    dindenault.WithMCPServerInfo(mcp.ServerInfo{
        Name:         "my-service",
        Version:      version, // e.g. injected with -ldflags
        Description:  "Search and edit my content",
        WebsiteURL:   "https://example.com/my-service",
        Instructions: "Find concepts with find_concepts before filtering search by them.",
        Icons:        []mcp.Icon{
            {Src: "https://example.com/icon.png", MimeType: "image/png", Sizes: []string{"256x256"}},
        },
    }),
    dindenault.WithMCPAuth("/mcp", logger, imasURL, nil, tools...),
)
```

`Instructions` is text for the model on how to use the tools together: the concepts behind them, which tool to call first, what an empty result can mean. It is sent as the initialize result's top-level `instructions` (spec `2025-03-26` and later, beside `serverInfo`, not in it), and clients may add it to the system prompt. Keep each tool's own rules in its description; instructions are for what spans tools. The stateless `server/discover` does not carry them.

`WebsiteURL` and `Icons` are the `websiteUrl` and `icons` of spec `2025-11-25`. An icon's `Src` must be an `https:` or `data:` URI that the client can fetch without a token, so serve it outside the `/mcp` auth.

A custom `Name` also becomes the audit event's `service` field, replacing the Lambda function name that is used with the default name. `title` (spec `2025-06-18`) and `description` (spec `2025-11-25`) in `serverInfo` are sent whenever set, whatever protocol version was negotiated; clients ignore fields they do not know.

For full control, register the server manually:

```go
server := mcp.NewServer("my-service", "2.1.0", tools...)
app := dindenault.New(logger,
    dindenault.WithService("/mcp", server),
)
```

### Skills

[Skills over MCP](https://modelcontextprotocol.io/extensions/skills/overview) (extension `io.modelcontextprotocol/skills`) serves [Agent Skills](https://agentskills.io/specification): workflow instructions the model picks by name and description and loads only when it needs them. Use a skill for what spans several tools (which tool to call first, what a field means, what an empty result says) and keep each tool's own rules in its description.

Each top-level directory of the file system is one skill. It holds a `SKILL.md` whose frontmatter has `name`, equal to the directory name, and `description`. Every other file under the directory is a supporting file, so keep only what the model may read there:

```
skills/
  archive-search/
    SKILL.md
    references/fields.md
```

```go
//go:embed skills
var skillFiles embed.FS

sub, _ := fs.Sub(skillFiles, "skills")

app := dindenault.New(logger,
    dindenault.WithMCPSkills(mcp.MustParseSkills(sub)),
    dindenault.WithMCPAuth("/mcp", logger, imasURL, nil, tools...),
)
```

The server then declares the `resources` capability and the extension, answers `skills/list` and `skills/get` with each skill's frontmatter and a manifest of its files (SHA-256 digest and size), and serves the files through `resources/list` and `resources/read` as `skill://<name>/<path>`. `ParseSkills` refuses a skill that breaks the Agent Skills naming rules or the extension's limits (512 files, 16 MiB). The extension is specified against the stateless `2026-07-28` revision; the methods are answered on the `initialize`-based revisions too, where a client that does not know the extension sees the files as plain resources. To point the model at a skill from the server's `Instructions`, name its URI, e.g. `skill://archive-search/SKILL.md`.

Without `WithChallenge`, `mcp.AuthMiddleware` lets the skill and resource methods through without a token, like `tools/list`: skills are fixed content with no user data.

### Prompts

Prompts are templates the user picks from the client's menu (a slash command or the "+" menu); the model does not choose them. They suit recurring tasks a user starts by name:

```go
similar := mcp.Prompt{
    Name:        "similar_articles",
    Title:       "Similar articles",
    Description: "Find articles like a given one",
    Arguments:   []mcp.PromptArgument{{Name: "uuid", Description: "The article's uuid", Required: true}},
    Messages: func(ctx context.Context, args map[string]string) ([]mcp.PromptMessage, error) {
        return []mcp.PromptMessage{
            mcp.UserMessage("Fetch article " + args["uuid"] + " and find similar articles from the last month."),
        }, nil
    },
}

app := dindenault.New(logger,
    dindenault.WithMCPPrompts(similar),
    dindenault.WithMCPAuth("/mcp", logger, imasURL, nil, tools...),
)
```

The server declares the `prompts` capability and answers `prompts/list` and `prompts/get`. Required arguments are checked before `Messages` runs, and `ctx` carries the caller's Authorization like a tool handler's. `prompts/list` is discovery and passes `mcp.AuthMiddleware` without a token (unless `WithChallenge`); `prompts/get` needs one, like `tools/call`.

### MCP Apps

[MCP Apps](https://modelcontextprotocol.io/extensions/apps/overview) (extension `io.modelcontextprotocol/ui`) lets a tool point to an HTML page that the host shows in a sandboxed iframe with the tool's result: a form, a list to tick, cards. Claude, Claude Desktop and VS Code show them; Claude Code and other hosts without the extension ignore the link and show the text result.

```go
//go:embed choices.html
var choicesHTML string

pick := mcp.Tool{
    Name:    "pick_section",
    UI:      &mcp.ToolUI{ResourceURI: "ui://my-server/choices"},
    Handler: pickSection, // returns a JSON object, and text hosts read it too
}

app := dindenault.New(logger,
    dindenault.WithMCPUIResources(mcp.UIResource{
        URI:  "ui://my-server/choices",
        Name: "choices",
        HTML: choicesHTML,
    }),
    dindenault.WithMCPAuth("/mcp", logger, imasURL, nil, pick),
)
```

- The tool's `_meta.ui` in `tools/list` carries `ResourceURI` and, when set, `Visibility` (`mcp.VisibilityModel`, `mcp.VisibilityApp`). A tool only for its app is left out of the model's list by the host, but the server still answers it: check its input like any tool's.
- Pages are served by `resources/list` and `resources/read` as `text/html;profile=mcp-app`, next to any skill files, and the server declares the extension. A page's `CSP`, `PrefersBorder` and `Domain` go out as its `_meta.ui`. Without `CSP` the host lets the page load nothing from elsewhere, so bundle its scripts and styles.
- With a UI, a `Handler`'s JSON object is also sent as the result's `structuredContent`, where the page reads it. The text block stays: hosts without apps, and the model, read that.
- The page calls tools through the host, with the user's own credentials; it never sees a token. `resources/read` passes `mcp.AuthMiddleware` without a token (unless `WithChallenge`), since a page is fixed and its data comes from tools.
- `mcp.InputFromContext(ctx).SupportsUI()` tells a handler whether the client declared MCP Apps. Only 2026-07-28 requests carry client capabilities, so it is false on older revisions even in hosts that show apps. Send the UI either way.
- `WithUIResources` panics on a URI without `ui://`, an empty name or page, a URI given twice, and a tool whose UI points to no registered page.

### Note on Global Interceptors

MCP handlers are plain HTTP handlers and are automatically registered
with `SkipGlobalInterceptors` — Connect interceptors registered with
`WithInterceptors` are never applied to them, and do not cause the
startup panic described in [Interceptor Architecture](#interceptor-architecture).
Authentication is handled by `WithMCPAuth`/`mcp.AuthMiddleware`, and
authorization per tool via `RequiredPermissions` or inside the tool
handlers themselves.

## Telemetry and Observability

Dindenault includes comprehensive support for observability through logging, tracing, and metrics.

### Optional OpenTelemetry Integration

OpenTelemetry integration is available as an optional feature. By default, dindenault uses no-op telemetry to keep dependencies minimal.

#### Without OpenTelemetry (Default)

```go
app := dindenault.New(logger,
    dindenault.WithInterceptors(
        dindenault.LoggingInterceptors(logger),
        // No telemetry - lightweight build
    ),
)
```

#### With OpenTelemetry

First install the OpenTelemetry submodule:

```bash
go get github.com/navigacontentlab/dindenault/otel@latest
```

Then use it in your application:

```go
import (
    "github.com/navigacontentlab/dindenault"
    "github.com/navigacontentlab/dindenault/otel"
    "github.com/aws/aws-sdk-go-v2/config"
)

// Load AWS config
awsConfig, err := config.LoadDefaultConfig(ctx)
if err != nil {
    return err
}

// Create OpenTelemetry provider
telemetryProvider := otel.New(awsConfig)

// Configure telemetry options
telemetryOpts := dindenault.TelemetryOptions{
    MetricNamespace: "MyService",
    OrganizationFn:  otel.DefaultOrganizationFunction,
}

// Initialize telemetry
shutdown, err := telemetryProvider.Initialize(ctx, "my-service", telemetryOpts)
if err != nil {
    return err
}
defer shutdown(ctx)

app := dindenault.New(logger,
    dindenault.WithInterceptors(
        dindenault.LoggingInterceptors(logger),
        dindenault.TelemetryInterceptor(logger, telemetryProvider, telemetryOpts),
    ),
)
```

#### Available Metrics

When using OpenTelemetry, the following metrics are collected:

- `rpc.requests`: Counter for incoming requests
- `rpc.responses`: Counter for outgoing responses  
- `rpc.duration_ms`: Histogram for request duration in milliseconds

All metrics include dimensions for service, method, and organization.

#### Explicitly Disabling Telemetry

```go
app := dindenault.New(logger,
    dindenault.WithNoopTelemetry(), // Explicitly disable telemetry
    dindenault.WithInterceptors(
        dindenault.LoggingInterceptors(logger),
    ),
)
```


### Benefits of Optional Telemetry

- **Minimal dependencies**: Applications that don't need telemetry won't pull in heavy OpenTelemetry dependencies
- **Clean separation**: Telemetry code is isolated in its own module  
- **Easy testing**: Use `NoopTelemetry{}` in tests
- **Flexible**: Easy to swap between different telemetry providers

## Architecture Details

Dindenault uses a Connect-native architecture where all functionality is implemented through Connect's built-in mechanisms:

### Connect-Native Approach

The implementation relies entirely on Connect's native capabilities:

1. **Connect Services with Built-in Compression**: Connect's built-in compression support via `WithCompressMinBytes` allows for efficient response compression with proper content negotiation.

2. **Connect Interceptors**: These operate at the RPC layer and provide logging, tracing, authentication, and metrics collection with full access to the Connect context.

### Benefits of Connect-Native Architecture

1. **Architectural consistency**: All functionality is handled within Connect's protocol mechanisms.
2. **Better protocol integration**: Connect's features are designed specifically for the Connect protocol.
3. **Per-service configuration**: Settings can be customized for each service based on its specific needs.
4. **Simplified code**: The solution is more maintainable with fewer layers and integration points.

## Advanced Features

### API Gateway Support

In addition to ALB support, Dindenault also supports API Gateway v2:

```go
// Use API Gateway handler instead of ALB handler
lambda.Start(app.HandleAPIGateway())
```

### Token Refresh for Long Operations

For long-running operations, `TokenRefresher` caches access tokens and
fetches new ones when they are about to expire:

```go
refresher := navigaid.NewTokenRefresher(logger, navigaid.AccessTokenEndpoint(imasURL))

accessToken, err := refresher.GetAccessToken(ctx, navigaIDToken)
if err != nil {
    return err
}
```

## Releasing

Dindenault uses semantic versioning for releases. You can create releases either manually using the Makefile or automatically via GitHub Actions.

### Automated Releases (Recommended)

Use the GitHub Actions workflow for automated releases:

1. Go to the "Actions" tab in GitHub
2. Select "Release" workflow
3. Click "Run workflow"
4. Choose the module (root or otel) and bump type (patch/minor/major)

The workflow will:
- Run tests to ensure everything passes
- Create and push the version tag
- Create a GitHub release with changelog reference

### Manual Releases

For local releases, use the `make release` command:

```bash
# Release the root module
make release MODULE=root BUMP=patch

# Release a submodule (e.g., otel)
make release MODULE=otel BUMP=minor
```

### Bump Types

- `patch`: Bug fixes and minor changes (e.g., v1.2.3 → v1.2.4)
- `minor`: New features, backward compatible (e.g., v1.2.3 → v1.3.0)
- `major`: Breaking changes (e.g., v1.2.3 → v2.0.0)

### Changelog

All notable changes are documented in [CHANGELOG.md](CHANGELOG.md). When making changes:

1. Add your changes under the `[Unreleased]` section
2. Use appropriate categories: Added, Changed, Deprecated, Removed, Fixed, Security
3. When releasing, the unreleased changes become part of the version history

## Contributing

### Running Tests

```bash
# Run all tests
go test -v ./...

# Run tests with race detection
go test -v -race ./...

# Run tests with coverage
go test -v -coverprofile=coverage.out ./...
```

### Linting

The project uses golangci-lint v2.8.0 with a comprehensive set of linters. The configuration has been updated to v2 format:

```bash
# Run linter locally
golangci-lint run

# Run with auto-fix where possible
golangci-lint run --fix

# Run with timeout for large projects
golangci-lint run --timeout=5m
```

#### Configuration Changes in v2

The `.golangci.yml` configuration has been updated for v2:
- Formatters (gofmt, goimports) are now in a separate `formatters` section
- Some linters have been removed or renamed (typecheck, gosimple, stylecheck, tenv)
- The `wsl` linter has been deprecated in favor of `wsl_v5`
