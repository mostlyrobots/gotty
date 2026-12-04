package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	noesctmpl "text/template"
	"time"

	"github.com/NYTimes/gziphandler"
	"github.com/gorilla/websocket"
	"github.com/pkg/errors"

	"github.com/sorenisanerd/gotty/bindata"
	"github.com/sorenisanerd/gotty/pkg/auth"
	"github.com/sorenisanerd/gotty/pkg/homedir"
	"github.com/sorenisanerd/gotty/pkg/randomstring"
	"github.com/sorenisanerd/gotty/webtty"
)

// Server provides a webtty HTTP endpoint.
type Server struct {
	factory          Factory
	options          *Options
	clientGoneCh     chan<- string
	authResolver     *auth.Resolver
	pluginRegistry   *PluginRegistry
	containerManager *ContainerManager
	sessionManager   *SessionManager
	previewManager   *PreviewManager

	upgrader         *websocket.Upgrader
	indexTemplate    *template.Template
	titleTemplate    *noesctmpl.Template
	manifestTemplate *template.Template
}

// New creates a new instance of Server.
// Server will use the New() of the factory provided to handle each request.
func New(factory Factory, options *Options) (*Server, error) {
	indexData, err := bindata.Fs.ReadFile("static/index.html")
	if err != nil {
		panic("index not found") // must be in bindata
	}
	if options.IndexFile != "" {
		path := homedir.Expand(options.IndexFile)
		indexData, err = os.ReadFile(path)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to read custom index file at `%s`", path)
		}
	}
	if options.IndexRewrite != nil {
		indexData = []byte(options.IndexRewrite(string(indexData)))
	}
	indexTemplate, err := template.New("index").Parse(string(indexData))
	if err != nil {
		panic("index template parse failed") // must be valid
	}

	manifestData, err := bindata.Fs.ReadFile("static/manifest.json")
	if err != nil {
		panic("manifest not found") // must be in bindata
	}
	manifestTemplate, err := template.New("manifest").Parse(string(manifestData))
	if err != nil {
		panic("manifest template parse failed") // must be valid
	}

	titleTemplate, err := noesctmpl.New("title").Parse(options.TitleFormat)

	// Resolve favicon: local file paths are read and converted to inline
	// base64 data URIs; URLs and data URIs are passed through as-is.
	if options.Favicon != "" {
		resolved, err := resolveFavicon(options.Favicon)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to resolve favicon `%s`", options.Favicon)
		}
		options.Favicon = resolved
		log.Printf("Custom favicon configured: %s", truncateForLog(options.Favicon))
	}
	if err != nil {
		return nil, errors.Wrapf(err, "failed to parse window title format `%s`", options.TitleFormat)
	}

	originChecker := checkSameOrigin
	if options.WSOrigin != "" {
		matcher, err := regexp.Compile(options.WSOrigin)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to compile regular expression of Websocket Origin: %s", options.WSOrigin)
		}
		originChecker = func(r *http.Request) bool {
			return matcher.MatchString(r.Header.Get("Origin"))
		}
	}

	var hostGroups []string
	if strings.TrimSpace(options.HostGroups) != "" {
		for _, g := range strings.Split(options.HostGroups, ",") {
			if trimmed := strings.TrimSpace(g); trimmed != "" {
				hostGroups = append(hostGroups, trimmed)
			}
		}
	}

	resolver := &auth.Resolver{
		PasswdPath: options.PasswdFile,
		GroupPath:  options.GroupFile,
		HostGroups: hostGroups,
	}

	pluginRegistry := NewPluginRegistry(options.PluginsDir, options.EnabledPlugins, options.ContainerImage)
	detectedRuntime := DetectContainerRuntime(options.ContainerRuntime)
	fallbackHost := strings.TrimSpace(options.ContainerRuntime) == "" && detectedRuntime == ""
	containerManager := NewContainerManager(options.ContainerRuntime, pluginRegistry, fallbackHost)

	spawner := func(user *auth.UserIdentity, sessionID SessionID, mode string) (Slave, error) {
		return containerManager.SpawnSlave(user, string(sessionID), mode)
	}

	return &Server{
		factory:          factory,
		options:          options,
		clientGoneCh:     options.ClientGoneCh,
		authResolver:     resolver,
		pluginRegistry:   pluginRegistry,
		containerManager: containerManager,
		sessionManager:   NewSessionManagerWithRegistry(spawner, pluginRegistry),
		previewManager:   NewPreviewManager(),

		upgrader: &websocket.Upgrader{
			ReadBufferSize:  1024,
			WriteBufferSize: 1024,
			Subprotocols:    webtty.Protocols,
			CheckOrigin:     originChecker,
		},
		indexTemplate:    indexTemplate,
		titleTemplate:    titleTemplate,
		manifestTemplate: manifestTemplate,
	}, nil
}

// SessionManager returns the server's active SessionManager.
func (server *Server) SessionManager() *SessionManager {
	return server.sessionManager
}

// PluginRegistry returns the server's active PluginRegistry.
func (server *Server) PluginRegistry() *PluginRegistry {
	if server.pluginRegistry == nil {
		return NewPluginRegistryFromSlice(nil, server.options.ContainerImage)
	}
	return server.pluginRegistry
}

// ContainerManager returns the server's active singleton ContainerManager.
func (server *Server) ContainerManager() *ContainerManager {
	return server.containerManager
}

// AuthResolver returns the server's /etc/passwd & /etc/group identity resolver.
func (server *Server) AuthResolver() *auth.Resolver {
	return server.authResolver
}

// Run starts the main process of the Server.
// The cancelation of ctx will shutdown the server immediately with aborting
// existing connections. Use WithGracefullContext() to support gracefull shutdown.
func (server *Server) Run(ctx context.Context, options ...RunOption) error {
	cctx, cancel := context.WithCancel(ctx)
	opts := &RunOptions{gracefullCtx: context.Background()}
	for _, opt := range options {
		opt(opts)
	}

	counter := newCounter(time.Duration(server.options.Timeout) * time.Second)

	path := server.options.Path
	if server.options.EnableRandomUrl {
		path = "/" + randomstring.Generate(server.options.RandomUrlLength) + "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if !strings.HasSuffix(path, "/") {
		path = path + "/"
	}
	handlers := server.setupHandlers(cctx, cancel, path, counter)
	srv, err := server.setupHTTPServer(handlers)
	if err != nil {
		return errors.Wrapf(err, "failed to setup an HTTP server")
	}

	if server.options.PermitWrite {
		log.Printf("Permitting clients to write input to the PTY.")
	}
	if server.options.Once {
		log.Printf("Once option is provided, accepting only one client")
	}

	if server.options.Port == "0" {
		log.Printf("Port number configured to `0`, choosing a random port")
	}

	// Parse comma-separated addresses for multi-interface binding
	addrs := strings.Split(server.options.Address, ",")
	for i := range addrs {
		addrs[i] = strings.TrimSpace(addrs[i])
	}

	scheme := "http"
	if server.options.EnableTLS {
		scheme = "https"
	}

	var crtFile, keyFile string
	if server.options.EnableTLS {
		crtFile = homedir.Expand(server.options.TLSCrtFile)
		keyFile = homedir.Expand(server.options.TLSKeyFile)
		log.Printf("TLS crt file: %s", crtFile)
		log.Printf("TLS key file: %s", keyFile)
	}

	listeners := make([]net.Listener, 0, len(addrs))
	for _, addr := range addrs {
		hostPort := net.JoinHostPort(addr, server.options.Port)
		listener, err := net.Listen("tcp", hostPort)
		if err != nil {
			for _, l := range listeners {
				l.Close()
			}
			return errors.Wrapf(err, "failed to listen at `%s`", hostPort)
		}
		listeners = append(listeners, listener)

		host, port, _ := net.SplitHostPort(listener.Addr().String())
		log.Printf("HTTP server is listening at: %s", scheme+"://"+net.JoinHostPort(host, port)+path)
	}
	if server.options.Address == "0.0.0.0" {
		_, port, _ := net.SplitHostPort(listeners[0].Addr().String())
		for _, address := range listAddresses() {
			log.Printf("Alternative URL: %s", scheme+"://"+net.JoinHostPort(address, port)+path)
		}
	}

	srvErr := make(chan error, len(listeners))
	for _, listener := range listeners {
		l := listener // capture
		go func() {
			var serveErr error
			if server.options.EnableTLS {
				serveErr = srv.ServeTLS(l, crtFile, keyFile)
			} else {
				serveErr = srv.Serve(l)
			}
			if serveErr != nil {
				srvErr <- serveErr
			}
		}()
	}

	go func() {
		select {
		case <-opts.gracefullCtx.Done():
			srv.Shutdown(context.Background())
		case <-cctx.Done():
		}
	}()

	select {
	case err = <-srvErr:
		if err == http.ErrServerClosed { // by gracefull ctx
			err = nil
		} else {
			cancel()
		}
	case <-cctx.Done():
		srv.Close()
		err = cctx.Err()
	}

	conn := counter.count()
	if conn > 0 {
		log.Printf("Waiting for %d connections to be closed", conn)
	}
	counter.wait()
	if server.previewManager != nil {
		server.previewManager.Close()
	}
	if server.sessionManager != nil {
		server.sessionManager.CloseAll()
	}

	return err
}

func (server *Server) setupHandlers(ctx context.Context, cancel context.CancelFunc, pathPrefix string, counter *counter) http.Handler {
	fs, err := fs.Sub(bindata.Fs, "static")
	if err != nil {
		log.Fatalf("failed to open static/ subdirectory of embedded filesystem: %v", err)
	}
	staticFileHandler := http.FileServer(http.FS(fs))

	var siteMux = http.NewServeMux()
	siteMux.HandleFunc(pathPrefix, server.handleIndex)
	siteMux.Handle(pathPrefix+"js/", http.StripPrefix(pathPrefix, staticFileHandler))
	siteMux.Handle(pathPrefix+"favicon.ico", http.StripPrefix(pathPrefix, staticFileHandler))
	siteMux.Handle(pathPrefix+"icon.svg", http.StripPrefix(pathPrefix, staticFileHandler))
	siteMux.Handle(pathPrefix+"css/", http.StripPrefix(pathPrefix, staticFileHandler))
	siteMux.Handle(pathPrefix+"icon_192.png", http.StripPrefix(pathPrefix, staticFileHandler))

	siteMux.HandleFunc(pathPrefix+"manifest.json", server.handleManifest)
	siteMux.HandleFunc(pathPrefix+"auth_token.js", server.handleAuthToken)
	siteMux.HandleFunc(pathPrefix+"config.js", server.handleConfig)
	siteMux.HandleFunc(pathPrefix+"themes.js", server.handleThemes)

	// Session management, container plugins, file transfer, user config & preview REST endpoints
	apiSessionsPath := pathPrefix + "api/sessions"
	apiSessionsSubPath := pathPrefix + "api/sessions/"
	siteMux.HandleFunc(apiSessionsPath, server.handleAPISessions)
	siteMux.HandleFunc(apiSessionsSubPath, func(w http.ResponseWriter, r *http.Request) {
		server.handleAPISessionByID(w, r, apiSessionsSubPath)
	})
	apiContainersPath := pathPrefix + "api/containers"
	apiContainersSubPath := pathPrefix + "api/containers/"
	siteMux.HandleFunc(apiContainersPath, server.handleAPIContainers)
	siteMux.HandleFunc(apiContainersSubPath, func(w http.ResponseWriter, r *http.Request) {
		server.handleAPIContainerByID(w, r, apiContainersSubPath)
	})
	siteMux.HandleFunc(pathPrefix+"api/user/config", server.handleAPIUserConfig)
	siteMux.HandleFunc(pathPrefix+"api/preview", server.handleAPIPreview)

	siteHandler := http.Handler(siteMux)

	if server.options.EnableBasicAuth {
		log.Printf("Using Basic Authentication")
		siteHandler = server.wrapBasicAuth(siteHandler, server.options.Credential)
	}

	wrappedHeaders := server.wrapHeaders(siteHandler)
	withGz := gziphandler.GzipHandler(wrappedHeaders)
	wsSafeGz := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			wrappedHeaders.ServeHTTP(w, r)
			return
		}
		withGz.ServeHTTP(w, r)
	})
	siteHandler = server.wrapLogger(wsSafeGz)

	previewPrefix := pathPrefix + "preview/"
	previewHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server.handlePreviewProxy(w, r, previewPrefix)
	})
	var wrappedPreview http.Handler = previewHandler
	if server.options.EnableBasicAuth {
		wrappedPreview = server.wrapBasicAuth(wrappedPreview, server.options.Credential)
	}
	wrappedPreview = server.wrapLogger(wrappedPreview)

	wsMux := http.NewServeMux()
	wsMux.Handle("/", siteHandler)
	wsMux.Handle(previewPrefix, wrappedPreview)
	wsMux.HandleFunc(pathPrefix+"preview", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, previewPrefix, http.StatusTemporaryRedirect)
	})
	wsMux.HandleFunc(pathPrefix+"ws", server.generateHandleWS(ctx, cancel, counter))
	siteHandler = http.Handler(wsMux)

	return siteHandler
}

func (server *Server) setupHTTPServer(handler http.Handler) (*http.Server, error) {
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	if server.options.EnableTLSClientAuth {
		tlsConfig, err := server.tlsConfig()
		if err != nil {
			return nil, errors.Wrapf(err, "failed to setup TLS configuration")
		}
		srv.TLSConfig = tlsConfig
	}

	return srv, nil
}

func (server *Server) tlsConfig() (*tls.Config, error) {
	caFile := homedir.Expand(server.options.TLSCACrtFile)
	caCert, err := os.ReadFile(caFile)
	if err != nil {
		return nil, errors.New("could not open CA crt file " + caFile)
	}
	caCertPool := x509.NewCertPool()
	if !caCertPool.AppendCertsFromPEM(caCert) {
		return nil, errors.New("could not parse CA crt file data in " + caFile)
	}
	tlsConfig := &tls.Config{
		ClientCAs:  caCertPool,
		ClientAuth: tls.RequireAndVerifyClientCert,
	}
	return tlsConfig, nil
}

// resolveFavicon converts a favicon reference into a ready-to-use href value.
//   - Local file paths are read from disk and converted to inline base64 data URIs.
//   - HTTP(S) URLs, data URIs, and protocol-relative URLs are passed through as-is.
//   - File expansion (~ → $HOME) is applied for local paths.
func resolveFavicon(raw string) (string, error) {
	// Pass through URLs, data URIs, and protocol-relative URLs
	if strings.HasPrefix(raw, "http://") ||
		strings.HasPrefix(raw, "https://") ||
		strings.HasPrefix(raw, "data:") ||
		strings.HasPrefix(raw, "//") {
		return raw, nil
	}

	// Treat as local file path
	path := homedir.Expand(raw)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	mime := mimeByExt(filepath.Ext(path))
	encoded := base64.StdEncoding.EncodeToString(data)
	return "data:" + mime + ";base64," + encoded, nil
}

// mimeByExt returns the MIME type for common favicon file extensions.
func mimeByExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".png":
		return "image/png"
	case ".ico":
		return "image/x-icon"
	case ".svg":
		return "image/svg+xml"
	case ".gif":
		return "image/gif"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	default:
		return "image/png"
	}
}

// truncateForLog shortens a data URI string for log output so we don't
// print multi-kilobyte base64 blobs in the startup log.
func truncateForLog(s string) string {
	if strings.HasPrefix(s, "data:") && len(s) > 120 {
		return s[:100] + "..." + s[len(s)-20:]
	}
	return s
}
