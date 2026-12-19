package http

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"

	"golang.org/x/crypto/acme/autocert"
	"rustdesk-server/api/global"
)

const acmeCacheDir = "/app/data/acme"

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func acmeDomain(raw string) (string, error) {
	domain := strings.ToLower(strings.TrimSpace(raw))
	if len(domain) > 253 || !strings.Contains(domain, ".") || net.ParseIP(domain) != nil {
		return "", errors.New("DESKFORGE_DOMAIN must be a public DNS hostname without scheme or port")
	}
	for _, label := range strings.Split(domain, ".") {
		if !dnsLabel.MatchString(label) {
			return "", errors.New("DESKFORGE_DOMAIN must be a public DNS hostname without scheme or port")
		}
	}
	return domain, nil
}

func httpsRedirect(domain string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "HTTPS required", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, "https://"+domain+r.URL.RequestURI(), http.StatusPermanentRedirect)
	})
}

func runACME(handler http.Handler, rawDomain string, restart <-chan struct{}) error {
	domain, err := acmeDomain(rawDomain)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(acmeCacheDir, 0700); err != nil {
		return fmt.Errorf("certificate cache: %w", err)
	}
	manager := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(domain),
		Cache:      autocert.DirCache(acmeCacheDir),
	}
	httpServer := &http.Server{
		Handler:           manager.HTTPHandler(httpsRedirect(domain)),
		ReadHeaderTimeout: ReadHeaderTimeout,
		IdleTimeout:       IdleTimeout,
		MaxHeaderBytes:    MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(global.Logger.Handler(), slog.LevelError),
	}
	tlsServer := &http.Server{
		Handler:           handler,
		TLSConfig:         manager.TLSConfig(),
		ReadHeaderTimeout: ReadHeaderTimeout,
		IdleTimeout:       IdleTimeout,
		MaxHeaderBytes:    MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(global.Logger.Handler(), slog.LevelError),
	}
	tlsServer.TLSConfig.MinVersion = tls.VersionTLS12
	getCertificate := tlsServer.TLSConfig.GetCertificate
	tlsServer.TLSConfig.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if !strings.EqualFold(hello.ServerName, domain) {
			return nil, errors.New("unconfigured TLS hostname")
		}
		return getCertificate(hello)
	}

	plain, err := net.Listen("tcp", ":80")
	if err != nil {
		return fmt.Errorf("HTTP challenge listener: %w", err)
	}
	defer plain.Close()
	secure, err := net.Listen("tcp", ":443")
	if err != nil {
		return fmt.Errorf("HTTPS listener: %w", err)
	}
	defer secure.Close()

	errs := make(chan error, 2)
	go func() { errs <- httpServer.Serve(plain) }()
	go func() { errs <- tlsServer.ServeTLS(secure, "", "") }()
	defer httpServer.Close()
	defer tlsServer.Close()
	select {
	case err := <-errs:
		return err
	case <-restart:
		return drainServers(httpServer, tlsServer)
	}
}
