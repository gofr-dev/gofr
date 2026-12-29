//go:build !gofr_nogrpc

package gofr

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	grpc_recovery "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/recovery"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/container"
	gofr_grpc "gofr.dev/pkg/gofr/grpc"
	"gofr.dev/pkg/gofr/internal/errhide"
	"gofr.dev/pkg/gofr/logging"
)

type grpcServer struct {
	// srvMu guards server, which ensureServer writes on the serve goroutine and Shutdown reads on the caller goroutine.
	srvMu              sync.Mutex
	server             *grpc.Server
	interceptors       []grpc.UnaryServerInterceptor
	streamInterceptors []grpc.StreamServerInterceptor
	options            []grpc.ServerOption
	port               int
	config             config.Config

	// lateUnary and lateStream hold the interceptors added after ensureServer built the server,
	// chained into one. The server's chain ends with runLateUnary and runLateStream, which run
	// them, so Enable*Auth and the AddGRPC*Interceptors methods work in either order around
	// RegisterService. Writers hold srvMu; RPCs only load the pointer.
	lateUnary  atomic.Pointer[grpc.UnaryServerInterceptor]
	lateStream atomic.Pointer[grpc.StreamServerInterceptor]
}

// errMsgGRPCOptionsIgnored is logged when server options are added after RegisterService built the
// gRPC server. Unlike interceptors, options cannot be applied to a running server.
const errMsgGRPCOptionsIgnored = "gRPC server was already created by RegisterService, ignoring %d server options: " +
	"options such as TLS credentials (grpc.Creds) are NOT active. Add them before registering gRPC services"

// defaultInterceptorCount is the number of interceptors registered by default (observability + recovery).
const defaultInterceptorCount = 2

var (
	errNonAddressable     = errors.New("cannot inject container as it is not addressable or is nil")
	errInvalidPort        = errors.New("invalid port number")
	errFailedCreateServer = errors.New("failed to create gRPC server")
)

// AddGRPCServerOptions allows users to add custom gRPC server options such as TLS configuration,
// timeouts, interceptors, and other server-specific settings in a single call.
//
// Example:
//
//	// Add TLS credentials and connection timeout in one call
//	creds, _ := credentials.NewServerTLSFromFile("server-cert.pem", "server-key.pem")
//	app.AddGRPCServerOptions(
//		grpc.Creds(creds),
//		grpc.ConnectionTimeout(10 * time.Second),
//	)
//
// This function accepts a variadic list of gRPC server options (grpc.ServerOption) and appends them
// to the server's configuration. It allows fine-tuning of the gRPC server's behavior during its initialization.
func (a *App) AddGRPCServerOptions(grpcOpts ...grpc.ServerOption) {
	if len(grpcOpts) == 0 {
		a.container.Logger.Debug("no gRPC server options provided")
		return
	}

	// nil when newGRPCServer failed -- typically an out-of-range GRPC_PORT -- and
	// factory.go logged and carried on. The same guard is on every method below
	// that reaches the server; without it a config typo panics in setup code.
	g := a.grpcServer
	if g == nil {
		a.container.Logger.Error("no gRPC server to add options to")
		return
	}

	if !g.addServerOptions(grpcOpts...) {
		a.container.Logger.Errorf(errMsgGRPCOptionsIgnored, len(grpcOpts))
		return
	}

	a.container.Logger.Debugf("adding %d gRPC server options", len(grpcOpts))
}

// AddGRPCUnaryInterceptors allows users to add custom gRPC interceptors.
// Example:
//
//	func loggingInterceptor(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo,
//	handler grpc.UnaryHandler) (interface{}, error) {
//		log.Printf("Received gRPC request: %s", info.FullMethod)
//		return handler(ctx, req)
//	}
//	app.AddGRPCUnaryInterceptors(loggingInterceptor)
func (a *App) AddGRPCUnaryInterceptors(interceptors ...grpc.UnaryServerInterceptor) {
	if len(interceptors) == 0 {
		a.container.Logger.Debug("no unary interceptors provided")
		return
	}

	g := a.grpcServer
	if g == nil {
		a.container.Logger.Error("no gRPC server to add unary interceptors to")
		return
	}

	a.container.Logger.Debugf("adding %d valid unary interceptors", len(interceptors))
	g.addUnaryInterceptors(interceptors...)
}

func (a *App) AddGRPCServerStreamInterceptors(interceptors ...grpc.StreamServerInterceptor) {
	if len(interceptors) == 0 {
		a.container.Logger.Debug("no stream interceptors provided")
		return
	}

	g := a.grpcServer
	if g == nil {
		a.container.Logger.Error("no gRPC server to add stream interceptors to")
		return
	}

	a.container.Logger.Debugf("adding %d stream interceptors", len(interceptors))
	g.addStreamInterceptors(interceptors...)
}

func newGRPCServer(c *container.Container, port int, cfg config.Config) (*grpcServer, error) {
	if port <= 0 || port > 65535 {
		return nil, fmt.Errorf("%w: %d", errInvalidPort, port)
	}

	registerGRPCMetrics(c)

	// Recovery runs inside observability, so a panicking handler still gets its RPC logged and measured with the
	// Internal status that recovery turns the panic into, and its span ended.
	recoverPanic := grpc_recovery.WithRecoveryHandlerContext(grpcPanicHandler(c.Logger))

	middleware := make([]grpc.UnaryServerInterceptor, 0, defaultInterceptorCount+1)
	streamMiddleware := make([]grpc.StreamServerInterceptor, 0, defaultInterceptorCount+1)

	// HIDE_INTERNAL_ERRORS: outermost, so observability inside it logs the original error and the
	// client gets the generic one. Off leaves the chain as it was.
	if errhide.Enabled() {
		middleware = append(middleware, hideErrorsUnaryInterceptor())
		streamMiddleware = append(streamMiddleware, hideErrorsStreamInterceptor(c.Logger))
	}

	middleware = append(middleware,
		gofr_grpc.ObservabilityInterceptor(c.Logger, c.Metrics()),
		grpc_recovery.UnaryServerInterceptor(recoverPanic))

	streamMiddleware = append(streamMiddleware,
		gofr_grpc.StreamObservabilityInterceptor(c.Logger, c.Metrics()),
		grpc_recovery.StreamServerInterceptor(recoverPanic))

	return &grpcServer{
		port:               port,
		interceptors:       middleware,
		streamInterceptors: streamMiddleware,
		config:             cfg,
	}, nil
}

// grpcPanicHandler logs a recovered handler panic with its stack trace, the same way an HTTP handler panic is
// logged, and returns a generic Internal status. Without it, the recovery middleware sends the client the panic
// value and the server's full stack trace as an Unknown error, and logs nothing.
func grpcPanicHandler(logger logging.Logger) grpc_recovery.RecoveryHandlerFuncContext {
	return func(_ context.Context, p any) error {
		logPanic(logger, p)

		return status.Error(codes.Internal, http.StatusText(http.StatusInternalServerError))
	}
}

// boxUnaryInterceptor hands the handler its context inside a ctxBox. gofr-cli's generated
// wrappers build their gofr.Context by hand from that context, so it holds a box from the start
// and Trace never has to write the field while other goroutines read it (issue #3823).
func boxUnaryInterceptor(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	return handler(newCtxBox(ctx), req)
}

// boxStreamInterceptor is boxUnaryInterceptor for streams: the handler's stream.Context() is a ctxBox.
func boxStreamInterceptor(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	return handler(srv, &boxedServerStream{ServerStream: ss, ctx: newCtxBox(ss.Context())})
}

type boxedServerStream struct {
	grpc.ServerStream

	ctx context.Context
}

func (s *boxedServerStream) Context() context.Context { return s.ctx }

// registerGRPCMetrics registers essential gRPC metrics.
func registerGRPCMetrics(c *container.Container) {
	c.Metrics().NewGauge("grpc_server_status", "gRPC server status (1=running, 0=stopped)")
	c.Metrics().NewCounter("grpc_server_errors_total", "Total gRPC server errors")
	c.Metrics().NewCounter("grpc_services_registered_total", "Total gRPC services registered")
	c.Metrics().NewCounter("app_grpc_rate_limit_exceeded_total", "Total gRPC requests rejected by rate limiter")
}

// ensureServer returns the server, creating it on first call. The check and the publish happen
// under a single hold — mirroring httpServer.run — so two concurrent callers cannot both observe
// nil and both build one, leaving the loser to Serve a server no later getServer sees and no
// Shutdown stops. The hold also covers the append to g.options.
//
// Building under the lock is safe: grpc.NewServer and reflection.Register do not block. The
// server is published only once fully set up, so a concurrent Shutdown sees either no server or
// a ready one, never a partially registered one. Callers use the returned copy for blocking
// calls such as Serve, which must never hold srvMu.
func (g *grpcServer) ensureServer() (*grpc.Server, error) {
	g.srvMu.Lock()
	defer g.srvMu.Unlock()

	if g.server != nil {
		return g.server, nil
	}

	// runLate* runs the interceptors added after this point; copies keep g.interceptors as given.
	// The box interceptors go after both, so no interceptor, early or late, can wrap the box away
	// before the handler sees it.
	unary := append(slices.Clone(g.interceptors), g.runLateUnary, boxUnaryInterceptor)
	stream := append(slices.Clone(g.streamInterceptors), g.runLateStream, boxStreamInterceptor)

	interceptorOption := grpc.ChainUnaryInterceptor(unary...)
	streamOpt := grpc.ChainStreamInterceptor(stream...)
	g.options = append(g.options, interceptorOption, streamOpt)

	srv := grpc.NewServer(g.options...)
	if srv == nil {
		return nil, errFailedCreateServer
	}

	enabled := strings.ToLower(g.config.GetOrDefault("GRPC_ENABLE_REFLECTION", "false"))
	if enabled == "true" { //nolint:goconst // standard boolean string
		reflection.Register(srv)
	}

	g.server = srv

	return srv, nil
}

// getServer returns the current server under the lock. Callers operate on the returned
// copy so a blocking call such as Serve or GracefulStop never holds srvMu.
func (g *grpcServer) getServer() *grpc.Server {
	g.srvMu.Lock()
	defer g.srvMu.Unlock()

	return g.server
}

func (g *grpcServer) Run(c *container.Container) {
	srv, err := g.ensureServer()
	if err != nil {
		c.Logger.Fatalf("failed to create gRPC server: %v", err)
		c.Metrics().IncrementCounter(context.Background(), "grpc_server_errors_total")

		return
	}

	if !isPortAvailable(g.port) {
		c.Logger.Fatalf("gRPC port %d is blocked or unreachable", g.port)
		c.Metrics().IncrementCounter(context.Background(), "grpc_server_errors_total")
		c.Metrics().SetGauge("grpc_server_status", 0)

		return
	}

	addr := ":" + strconv.Itoa(g.port)

	c.Logger.Infof("starting gRPC server at %s", addr)

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
	if err != nil {
		c.Logger.Errorf("error in starting gRPC server at %s: %s", addr, err)
		c.Metrics().IncrementCounter(context.Background(), "grpc_server_errors_total")
		c.Metrics().SetGauge("grpc_server_status", 0)

		return
	}

	c.Metrics().SetGauge("grpc_server_status", 1)
	c.Logger.Infof("gRPC server started successfully on %s", addr)

	if err := srv.Serve(listener); err != nil {
		c.Logger.Errorf("error in starting gRPC server at %s: %s", addr, err)
		c.Metrics().IncrementCounter(context.Background(), "grpc_server_errors_total")
		c.Metrics().SetGauge("grpc_server_status", 0)

		return
	}

	c.Logger.Infof("gRPC server stopped on %s", addr)
	c.Metrics().SetGauge("grpc_server_status", 0)
}

func (g *grpcServer) Shutdown(ctx context.Context) error {
	return ShutdownWithContext(ctx, func(_ context.Context) error {
		g.gracefulStop()

		return nil
	}, func() error {
		g.forceStop()

		return nil
	})
}

// gracefulStop drains in-flight RPCs and returns when they are done. It is a no-op if no
// server was ever created, which is the case when no service has been registered.
func (g *grpcServer) gracefulStop() {
	if srv := g.getServer(); srv != nil {
		srv.GracefulStop()
	}
}

// forceStop closes the listener and cuts in-flight RPCs. Same no-op contract as gracefulStop.
func (g *grpcServer) forceStop() {
	if srv := g.getServer(); srv != nil {
		srv.Stop()
	}
}

// RegisterService adds a gRPC service to the GoFr application.
func (a *App) RegisterService(desc *grpc.ServiceDesc, impl any) {
	g := a.grpcServer
	if g == nil {
		a.container.Logger.Errorf("no gRPC server to register service %s on", desc.ServiceName)
		return
	}

	srv, err := g.ensureServer()
	if err != nil {
		a.container.Logger.Errorf("failed to create gRPC server for service %s: %v", desc.ServiceName, err)
		return
	}

	a.container.Logger.Infof("registering gRPC Service: %s", desc.ServiceName)
	srv.RegisterService(desc, impl)

	a.container.Metrics().IncrementCounter(context.Background(), "grpc_services_registered_total")

	err = injectContainer(impl, a.container)
	if err != nil {
		a.container.Logger.Fatalf("failed to inject container into gRPC service %s: %v", desc.ServiceName, err)
	}

	a.grpcRegistered = true
	a.container.Logger.Infof("successfully registered gRPC service: %s", desc.ServiceName)
}

func injectContainer(impl any, c *container.Container) error {
	val := reflect.ValueOf(impl)

	// Note: returning nil for the cases where user does not want to inject the container altogether and
	// not to break any existing implementation for the users that are using gRPC server. If users are
	// expecting the container to be injected and are passing non-addressable server struct, we have the
	// DEBUG log for the same.
	if val.Kind() != reflect.Pointer {
		c.Logger.Debugf("cannot inject container into non-addressable implementation of `%s`, consider using pointer",
			val.Type().Name())

		return nil
	}

	val = val.Elem()
	tVal := val.Type()

	for i := 0; i < val.NumField(); i++ {
		f := tVal.Field(i)
		v := val.Field(i)

		if f.Type == reflect.TypeOf(c) {
			if !v.CanSet() {
				c.Logger.Error(errNonAddressable)
				return errNonAddressable
			}

			v.Set(reflect.ValueOf(c))

			// early return expecting only one container field necessary for one gRPC implementation
			return nil
		}

		if f.Type == reflect.TypeOf(*c) {
			if !v.CanSet() {
				c.Logger.Error(errNonAddressable)
				return errNonAddressable
			}

			v.Set(reflect.ValueOf(*c))

			// early return expecting only one container field necessary for one gRPC implementation
			return nil
		}
	}

	return nil
}

// addServerOptions adds opts to the options the server is built with. It reports false, adding
// nothing, once the server exists: options cannot be applied to a built server. The check and the
// append are one step under srvMu, the lock ensureServer reads g.options under.
func (g *grpcServer) addServerOptions(opts ...grpc.ServerOption) bool {
	g.srvMu.Lock()
	defer g.srvMu.Unlock()

	if g.server != nil {
		return false
	}

	g.options = append(g.options, opts...)

	return true
}

// addUnaryInterceptors adds interceptors to the chain the server is built with or, once the
// server exists, to the late chain that runs at the end of it.
func (g *grpcServer) addUnaryInterceptors(interceptors ...grpc.UnaryServerInterceptor) {
	g.srvMu.Lock()
	defer g.srvMu.Unlock()

	if g.server == nil {
		g.interceptors = append(g.interceptors, interceptors...)
		return
	}

	for _, next := range interceptors {
		chained := next
		if late := g.lateUnary.Load(); late != nil {
			chained = chainUnary(*late, next)
		}

		g.lateUnary.Store(&chained)
	}
}

// addStreamInterceptors is addUnaryInterceptors for stream interceptors.
func (g *grpcServer) addStreamInterceptors(interceptors ...grpc.StreamServerInterceptor) {
	g.srvMu.Lock()
	defer g.srvMu.Unlock()

	if g.server == nil {
		g.streamInterceptors = append(g.streamInterceptors, interceptors...)
		return
	}

	for _, next := range interceptors {
		chained := next
		if late := g.lateStream.Load(); late != nil {
			chained = chainStream(*late, next)
		}

		g.lateStream.Store(&chained)
	}
}

// runLateUnary is the last interceptor of the server's chain. It runs the interceptors added after
// the server was built, or goes straight to the handler when there are none.
func (g *grpcServer) runLateUnary(ctx context.Context, req any, info *grpc.UnaryServerInfo,
	handler grpc.UnaryHandler) (any, error) {
	late := g.lateUnary.Load()
	if late == nil {
		return handler(ctx, req)
	}

	return (*late)(ctx, req, info, handler)
}

// runLateStream is runLateUnary for stream RPCs.
func (g *grpcServer) runLateStream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo,
	handler grpc.StreamHandler) error {
	late := g.lateStream.Load()
	if late == nil {
		return handler(srv, ss)
	}

	return (*late)(srv, ss, info, handler)
}

// chainUnary returns an interceptor that runs outer, then inner, then the handler.
func chainUnary(outer, inner grpc.UnaryServerInterceptor) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		return outer(ctx, req, info, func(ctx context.Context, req any) (any, error) {
			return inner(ctx, req, info, handler)
		})
	}
}

// chainStream is chainUnary for stream interceptors.
func chainStream(outer, inner grpc.StreamServerInterceptor) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		return outer(srv, ss, info, func(srv any, ss grpc.ServerStream) error {
			return inner(srv, ss, info, handler)
		})
	}
}
