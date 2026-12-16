// Copyright (c) 2018 Palantir Technologies. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package httpclient

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/url"
	"time"

	"github.com/palantir/conjure-go-runtime/v3/conjure-go-client/httpclient/internal"
	"github.com/palantir/conjure-go-runtime/v3/conjure-go-client/httpclient/internal/refreshingclient"
	"github.com/palantir/conjure-go-runtime/v3/conjure-go-contract/errors"
	"github.com/palantir/pkg/bytesbuffers"
	"github.com/palantir/pkg/refreshable/v2"
	werror "github.com/palantir/witchcraft-go-error"
)

// ClientParam is a param that can be used to build
type ClientParam interface {
	apply(builder *clientBuilder) error
}

type HTTPClientParam interface {
	applyHTTPClient(builder *httpClientBuilder) error
}

// ClientOrHTTPClientParam is a param that can be used to build a Client or an http.Client
type ClientOrHTTPClientParam interface {
	ClientParam
	HTTPClientParam
}

// clientParamFunc is a convenience type that helps build a ClientParam. Use when you want a param that can be used to
// build a Client and *not* an http.Client
type clientParamFunc func(builder *clientBuilder) error

func (f clientParamFunc) apply(b *clientBuilder) error {
	return f(b)
}

// httpClientParamFunc is a convenience type that helps build a HTTPClientParam. Use when you want a param that can be used to
// build an http.Client and *not* a Client
type httpClientParamFunc func(builder *httpClientBuilder) error

func (f httpClientParamFunc) applyHTTPClient(b *httpClientBuilder) error {
	return f(b)
}

// clientOrHTTPClientParamFunc is a convenience type that helps build a ClientOrHTTPClientParam. Use when you want a param that can be used to
// either as an Client or a http.Client
type clientOrHTTPClientParamFunc func(builder *httpClientBuilder) error

func (f clientOrHTTPClientParamFunc) apply(b *clientBuilder) error {
	return f(b.HTTP)
}

func (f clientOrHTTPClientParamFunc) applyHTTPClient(b *httpClientBuilder) error {
	return f(b)
}

func WithConfig(c ClientConfig) ClientParam {
	return clientParamFunc(func(b *clientBuilder) error {
		params, err := configToParams(c)
		if err != nil {
			return err
		}
		for _, p := range params {
			if err := p.apply(b); err != nil {
				return err
			}
		}
		return nil
	})
}

func WithConfigForHTTPClient(c ClientConfig) HTTPClientParam {
	return httpClientParamFunc(func(b *httpClientBuilder) error {
		params, err := configToParams(c)
		if err != nil {
			return err
		}
		for _, p := range params {
			httpClientParam, ok := p.(HTTPClientParam)
			if !ok {
				return werror.Error("param from config was not a http client builder param")
			}
			if err := httpClientParam.applyHTTPClient(b); err != nil {
				return err
			}
		}
		return nil
	})
}

func WithServiceName(serviceName string) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.ServiceName = refreshable.New(serviceName)
		return nil
	})
}

// WithMiddleware will be invoked for custom HTTP behavior after the
// underlying transport is initialized. Each handler added "wraps" the previous
// round trip, so it will see the request first and the response last.
func WithMiddleware(h Middleware) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.Middlewares = append(b.Middlewares, h)
		return nil
	})
}

// WithTLSCABytes sets the root CA certificates for the HTTP client's TLS config using a refreshable
// source of PEM-encoded bytes. The TLS configuration will be rebuilt whenever the refreshable updates.
// This is useful when the CA certificates are available in memory rather than on disk and may change over time.
func WithTLSCABytes(caBytes refreshable.Refreshable[[][]byte]) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TLSCABytes = caBytes
		return nil
	})
}

// WithInnerMiddleware is like WithMiddleware, but adds the handler to the
// beginning of the middleware chain. This function will see the request last
// (after all already-configured middleware) and see the response first.
// This is useful for middleware that wants to mutate the request, including
// overwriting actions from previous middleware.
func WithInnerMiddleware(h Middleware) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.Middlewares = append([]Middleware{h}, b.Middlewares...)
		return nil
	})
}

func WithAddHeader(key, value string) ClientOrHTTPClientParam {
	return WithInnerMiddleware(MiddlewareFunc(func(req *http.Request, next http.RoundTripper) (*http.Response, error) {
		req.Header.Add(key, value)
		return next.RoundTrip(req)
	}))
}

func WithSetHeader(key, value string) ClientOrHTTPClientParam {
	return WithInnerMiddleware(MiddlewareFunc(func(req *http.Request, next http.RoundTripper) (*http.Response, error) {
		req.Header.Set(key, value)
		return next.RoundTrip(req)
	}))
}

// WithAuthToken sets the Authorization header to a static bearerToken.
func WithAuthToken(bearerToken string) ClientOrHTTPClientParam {
	return WithAuthTokenProvider(func(context.Context) (string, error) {
		return bearerToken, nil
	})
}

// WithAuthTokenProvider calls provideToken() and sets the Authorization header.
func WithAuthTokenProvider(provideToken TokenProvider) ClientOrHTTPClientParam {
	return WithInnerMiddleware(&authTokenMiddleware{provideToken: provideToken})
}

// WithUserAgent sets the User-Agent header.
func WithUserAgent(userAgent string) ClientOrHTTPClientParam {
	return WithSetHeader("User-Agent", userAgent)
}

// WithConjureErrorParameterFormat sets the "Accept-Conjure-Error-Parameter-Format" header on
// every request so that conjure servers serialize error parameters in the requested format.
func WithConjureErrorParameterFormat(format errors.ConjureErrorParameterFormat) ClientOrHTTPClientParam {
	return WithSetHeader(errors.AcceptConjureErrorParameterFormatHeader, string(format))
}

// WithOverrideRequestHost overrides the request Host from the default URL.Host
func WithOverrideRequestHost(host string) ClientOrHTTPClientParam {
	return WithInnerMiddleware(MiddlewareFunc(func(req *http.Request, next http.RoundTripper) (*http.Response, error) {
		req.Host = host
		return next.RoundTrip(req)
	}))
}

// WithMetrics enables the "client.response" metric. See MetricsMiddleware for details.
// The serviceName will appear as the "service-name" tag.
func WithMetrics(tagProviders ...TagsProvider) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.DisableMetrics = refreshable.New(false)
		b.MetricsTagProviders = append(b.MetricsTagProviders, tagProviders...)
		return nil
	})
}

// WithoutMetrics disables the "client.response" metric.
// Also clears any b.MetricsTagProviders that were set
func WithoutMetrics() ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.DisableMetrics = refreshable.New(true)
		b.MetricsTagProviders = nil
		return nil
	})
}

// WithBytesBufferPool stores a bytes buffer pool on the client for use in encoding request bodies.
// This prevents allocating a new byte buffer for every request.
func WithBytesBufferPool(pool bytesbuffers.Pool) ClientParam {
	return clientParamFunc(func(b *clientBuilder) error {
		b.BytesBufferPool = pool
		return nil
	})
}

// WithDisablePanicRecovery disables the enabled-by-default panic recovery middleware.
// If the request was otherwise succeeding (err == nil), we return a new werror with
// the recovered object as an unsafe param. If there's an error, we werror.Wrap it.
// If errMiddleware is not nil, it is invoked on the recovered object.
func WithDisablePanicRecovery() ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.DisableRecovery = true
		return nil
	})
}

// WithDisableTracing disables the enabled-by-default tracing middleware which
// instructs the client to propagate trace information using the go-zipkin libraries
// method of attaching traces to requests. The server at the other end of such a request should
// be instrumented to read zipkin-style headers
//
// If a trace is already attached to a request context, then the trace is continued. Otherwise, no
// trace information is propagate. This will not create a span if one does not exist.
func WithDisableTracing() ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.DisableRequestSpan = true
		return nil
	})
}

// WithDisableTraceHeaderPropagation disables the enabled-by-default traceId header propagation
// By default, if witchcraft-logging has attached a traceId to the context of the request (for service and request logging),
// then the client will attach this traceId as a header for future services to do the same if desired
func WithDisableTraceHeaderPropagation() ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.DisableTraceHeaders = true
		return nil
	})
}

// WithHTTPTimeout sets the timeout on the http client.
// If unset, the client defaults to 1 minute.
func WithHTTPTimeout(timeout time.Duration) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.Timeout = refreshable.New(timeout)
		return nil
	})
}

// WithDisableHTTP2 skips the default behavior of configuring
// the transport with http2.ConfigureTransport.
func WithDisableHTTP2() ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.DisableHTTP2 = true
			return p
		})
		return nil
	})
}

// WithDisableTLS12FallbackOnTimeout disables retrying a timed-out TLS handshake using TLS 1.2 for clients configured to
// support TLS 1.3 or later.
//
// By default, if the active client configuration supports both TLS >=1.3 and 1.2 and a handshake times out before any
// HTTP request headers are written, the client retries the handshake using TLS 1.2. Fallback requires an active request
// context and either an empty request body or a body that can be recreated successfully using http.Request.GetBody.
// Request bodies created with RequestBodyStreamOnce, and any other non-empty request whose GetBody is nil or returns an
// error, cannot perform the initial fallback. Once fallback has been learned for a route, requests use TLS 1.2 directly
// and do not need replayable bodies. This option disables that behavior.
//
// After a successful fallback, later requests to the same canonical origin through the same proxy route use the TLS 1.2
// transport directly. This learned routing is cleared when the transport or TLS configuration refreshes. The request
// that discovers the issue can incur the TLS handshake timeout, which defaults to 10 seconds, and its request or client
// timeout must leave enough time for the fallback attempt. Concurrent requests that began before fallback was learned
// can each incur the primary timeout.
//
// Although the intent is to retry only failed TLS 1.3 handshakes, the Go APIs do not expose a negotiated TLS version for
// a failed handshake. Eligibility is therefore based on the active client configuration. If a client that permits TLS
// 1.3+ attempts to negotiate TLS 1.2 and that handshake times out, the connection is still retried using TLS 1.2.
//
// The TLS 1.2 fallback behavior exists to handle the issue outlined in https://github.com/golang/go/issues/79626 where
// HTTP clients built using Go 1.27 that negotiate TLS 1.3 connections can exhibit timeouts not observed when building
// using Go 1.26 or earlier in certain environments or circumstances.
func WithDisableTLS12FallbackOnTimeout() ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.DisableTLS12FallbackOnTimeout = true
			return p
		})
		return nil
	})
}

// WithHTTP2ReadIdleTimeout configures the HTTP/2 ReadIdleTimeout.
// A ReadIdleTimeout > 0 will enable health checks and allows broken/idle
// connections to be pruned more quickly, preventing the client from
// attempting to re-use connections that will no longer work.
// If the HTTP/2 connection has not received any frames after the ReadIdleTimeout period,
// then periodic pings (health checks) will be sent to the server before attempting to close the connection.
// The amount of time to wait for the ping response can be configured by the WithHTTP2PingTimeout param.
// If unset, the client defaults to 30 seconds, if HTTP2 is enabled.
func WithHTTP2ReadIdleTimeout(timeout time.Duration) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.HTTP2ReadIdleTimeout = timeout
			return p
		})
		return nil
	})
}

// WithHTTP2PingTimeout configures the amount of time to wait for a ping response
// before closing an HTTP/2 connection. The PingTimeout is only valid when
// the ReadIdleTimeout is > 0 otherwise pings (health checks) are not enabled.
// If unset, the client defaults to 15 seconds, if HTTP/2 is enabled and the ReadIdleTimeout is > 0.
func WithHTTP2PingTimeout(timeout time.Duration) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.HTTP2PingTimeout = timeout
			return p
		})
		return nil
	})
}

// WithMaxIdleConns sets the number of reusable TCP connections the client
// will maintain. If unset, the client defaults to 200.
func WithMaxIdleConns(conns int) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.MaxIdleConns = conns
			return p
		})
		return nil
	})
}

// WithMaxIdleConnsPerHost sets the number of reusable TCP connections the client
// will maintain per destination. If unset, the client defaults to 100.
func WithMaxIdleConnsPerHost(conns int) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.MaxIdleConnsPerHost = conns
			return p
		})
		return nil
	})
}

// WithNoProxy nils out the Proxy field of the http.Transport,
// ignoring any proxy set in the process's environment.
// If unset, the default is http.ProxyFromEnvironment.
func WithNoProxy() ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.ProxyURL = nil
			p.ProxyFromEnvironment = false
			return p
		})
		return nil
	})
}

// WithProxyFromEnvironment can be used to set the HTTP(s) proxy to use
// the Go standard library's http.ProxyFromEnvironment.
func WithProxyFromEnvironment() ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.ProxyFromEnvironment = true
			return p
		})
		return nil
	})
}

// WithProxyURL can be used to set a socks5 or HTTP(s) proxy.
// Explicit URLs take precedence over environment proxies.
func WithProxyURL(proxyURLString string) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		proxyURL, err := url.Parse(proxyURLString)
		if err != nil {
			return werror.Wrap(err, "failed to parse proxy url")
		}
		switch proxyURL.Scheme {
		case "http", "https", "socks5", "socks5h":
			b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
				p.ProxyURL = proxyURL
				return p
			})
		default:
			return werror.Error("unrecognized proxy scheme", werror.SafeParam("scheme", proxyURL.Scheme))
		}
		return nil
	})
}

// WithProxyUserAgent sets the User-Agent header sent on CONNECT requests to an HTTP(S) proxy.
func WithProxyUserAgent(userAgent string) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.ProxyUserAgent = &userAgent
			return p
		})
		return nil
	})
}

// WithTLSConfig sets the SSL/TLS configuration for the HTTP client's Transport using a copy of the provided config.
// The palantir/pkg/tlsconfig package is recommended to build a tls.Config from sane defaults.
func WithTLSConfig(conf *tls.Config) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		if conf == nil {
			b.TLSConfig = nil
		} else {
			b.TLSConfig = conf.Clone()
		}
		// A key exchange mode applied before this config does not apply to it.
		b.TLSConfigKeyExchangeMode = nil
		return nil
	})
}

// WithTLSMinVersion sets the minimum TLS version while preserving CA and client certificate refresh.
// Use a crypto/tls version constant, such as tls.VersionTLS12. Zero uses the Go default.
// When combining with WithTLSConfig, apply WithTLSMinVersion after WithTLSConfig.
func WithTLSMinVersion(version uint16) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		if b.TLSConfig != nil {
			b.TLSConfig.MinVersion = version
		}
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.TLSConfigurationParams.MinVersion = &version
			return p
		})
		return nil
	})
}

// WithTLSMaxVersion sets the maximum TLS version while preserving CA and client certificate refresh.
// Use a crypto/tls version constant, such as tls.VersionTLS12. Zero uses the Go default.
// When combining with WithTLSConfig, apply WithTLSMaxVersion after WithTLSConfig.
func WithTLSMaxVersion(version uint16) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		if b.TLSConfig != nil {
			b.TLSConfig.MaxVersion = version
		}
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.TLSConfigurationParams.MaxVersion = version
			return p
		})
		return nil
	})
}

// WithTLSKeyExchangeMode sets the TLS key exchange mode while preserving CA and client certificate refresh. See
// TLSKeyExchangeMode for the available modes. An empty mode is equivalent to TLSKeyExchangePreferPQ.
// When combining with WithTLSConfig, apply WithTLSKeyExchangeMode after WithTLSConfig; if WithTLSConfig is applied
// after WithTLSKeyExchangeMode, the key exchange groups of the provided config are used. The mode is applied after
// the TLS version bounds regardless of the order of the params, so STRICT_PQ always requires TLS 1.3.
func WithTLSKeyExchangeMode(mode TLSKeyExchangeMode) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		if err := refreshingclient.ValidateTLSKeyExchangeMode(string(mode)); err != nil {
			return err
		}
		if b.TLSConfig != nil {
			modeStr := string(mode)
			b.TLSConfigKeyExchangeMode = &modeStr
		}
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.TLSConfigurationParams.KeyExchangeMode = string(mode)
			return p
		})
		return nil
	})
}

// WithTLSServerName sets the name used to verify server certificates and sent as SNI, in place of the host of
// the request URL, while preserving CA and client certificate refresh. The name applies to every URI of the client,
// which is useful when a server is dialed by an address that its certificate does not identify. It also applies to
// the TLS connection to an HTTPS proxy. An empty name restores the default behavior.
// When combining with WithTLSConfig, apply WithTLSServerName after WithTLSConfig.
func WithTLSServerName(serverName string) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		if b.TLSConfig != nil {
			b.TLSConfig.ServerName = serverName
		}
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.TLSConfigurationParams.ServerName = serverName
			return p
		})
		return nil
	})
}

// WithTLSInsecureSkipVerify sets the InsecureSkipVerify field for the HTTP client's tls config.
// This option should only be used in clients that have way to establish trust with servers.
// If WithTLSConfig is used, the config's InsecureSkipVerify is set to true.
func WithTLSInsecureSkipVerify() ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		if b.TLSConfig != nil {
			b.TLSConfig.InsecureSkipVerify = true
		}
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.TLSConfigurationParams.InsecureSkipVerify = true
			return p
		})
		return nil
	})
}

// WithKeyAndCertFile sets the client TLS certificate and key file paths.
// The files are read when the client is created and on each request to support certificate rotation.
func WithKeyAndCertFile(keyFile string, certFile string) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.TLSConfigurationParams.KeyFile = keyFile
			p.TLSConfigurationParams.CertFile = certFile
			return p
		})
		return nil
	})
}

// WithDynamicCertReload enables re-reading client TLS cert/key files on each TLS handshake.
// By default, client certificates are loaded once at client creation time. When this option is
// enabled, the cert and key files are re-read from disk on every TLS handshake, allowing the
// client to pick up rotated certificates without restarting.
func WithDynamicCertReload() ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.TLSConfigurationParams.DynamicCertReload = true
			return p
		})
		return nil
	})
}

// WithTLSDisableSystemCertPool disables trusting system CA certificates, using only explicitly configured CAs.
// If no CAs are configured, the client trusts no server certificates.
// This option has no effect when WithTLSConfig supplies a custom TLS configuration.
func WithTLSDisableSystemCertPool() ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.TLSConfigurationParams.DisableSystemCertPool = true
			return p
		})
		return nil
	})
}

// WithCAFiles sets the CA certificate file paths for the client's TLS configuration.
// The files are read when the client is created and periodically refreshed to support certificate rotation.
func WithCAFiles(CAFiles []string) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.TLSConfigurationParams.CAFiles = CAFiles
			return p
		})
		return nil
	})
}

// WithDialTimeout sets the timeout on the Dialer.
// If unset, the client defaults to 90 seconds.
func WithDialTimeout(timeout time.Duration) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.DialerParams = refreshable.View(b.DialerParams, func(p refreshingclient.DialerParams) refreshingclient.DialerParams {
			p.DialTimeout = timeout
			return p
		})
		return nil
	})
}

// WithIdleConnTimeout sets the timeout for idle connections.
// If unset, the client defaults to 90 seconds.
func WithIdleConnTimeout(timeout time.Duration) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.IdleConnTimeout = timeout
			return p
		})
		return nil
	})
}

// WithTLSHandshakeTimeout sets the timeout for TLS handshakes.
// If unset, the client defaults to 10 seconds.
func WithTLSHandshakeTimeout(timeout time.Duration) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.TLSHandshakeTimeout = timeout
			return p
		})
		return nil
	})
}

// WithExpectContinueTimeout sets the timeout to receive the server's first response headers after
// fully writing the request headers if the request has an "Expect: 100-continue" header.
// If unset, the client defaults to 1 second.
func WithExpectContinueTimeout(timeout time.Duration) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.ExpectContinueTimeout = timeout
			return p
		})
		return nil
	})
}

// WithResponseHeaderTimeout specifies the amount of time to wait for a server's response headers after fully writing
// the request (including its body, if any). This time does not include the time to read the response body. If unset,
// the client defaults to having no response header timeout.
func WithResponseHeaderTimeout(timeout time.Duration) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.ResponseHeaderTimeout = timeout
			return p
		})
		return nil
	})
}

// WithKeepAlive sets the keep alive frequency on the Dialer.
// If unset, the client defaults to 30 seconds.
func WithKeepAlive(keepAlive time.Duration) ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.DialerParams = refreshable.View(b.DialerParams, func(p refreshingclient.DialerParams) refreshingclient.DialerParams {
			p.KeepAlive = keepAlive
			return p
		})
		return nil
	})
}

// WithBaseURLs sets the base URLs for every request. This is meant to be used in conjunction with WithPath.
func WithBaseURLs(urls []string) ClientParam {
	return clientParamFunc(func(b *clientBuilder) error {
		b.URIs = refreshable.New(urls)
		return nil
	})
}

// WithRefreshableBaseURLs sets the base URLs for every request. This is meant to be used in conjunction with WithPath.
func WithRefreshableBaseURLs(urls refreshable.Refreshable[[]string]) ClientParam {
	return clientParamFunc(func(b *clientBuilder) error {
		b.URIs = urls
		return nil
	})
}

// WithAllowCreateWithEmptyURIs prevents NewClient from returning an error when the URI slice is empty.
// This is useful when the URIs are not known at client creation time but will be populated by a refreshable.
// Requests will error if attempted before URIs are populated.
func WithAllowCreateWithEmptyURIs() ClientParam {
	return clientParamFunc(func(b *clientBuilder) error {
		b.AllowEmptyURIs = true
		return nil
	})
}

// WithMaxBackoff sets the maximum backoff between retried calls to the same URI.
// Defaults to 2 seconds. <= 0 indicates no limit.
func WithMaxBackoff(maxBackoff time.Duration) ClientParam {
	return clientParamFunc(func(b *clientBuilder) error {
		b.RetryParams = refreshable.View(b.RetryParams, func(r refreshingclient.RetryParams) refreshingclient.RetryParams {
			r.MaxBackoff = maxBackoff
			return r
		})
		return nil
	})
}

// WithInitialBackoff sets the initial backoff between retried calls to the same URI. Defaults to 250ms.
func WithInitialBackoff(initialBackoff time.Duration) ClientParam {
	return clientParamFunc(func(b *clientBuilder) error {
		b.RetryParams = refreshable.View(b.RetryParams, func(r refreshingclient.RetryParams) refreshingclient.RetryParams {
			r.InitialBackoff = initialBackoff
			return r
		})
		return nil
	})
}

// WithMaxRetries sets the maximum number of retries on transport errors for every request. Backoffs are
// also capped at this.
// If unset, the client defaults to 2 * size of URIs
// TODO (#151): Rename to WithMaxAttempts and set maxAttempts directly using the argument provided to the function.
func WithMaxRetries(maxTransportRetries int) ClientParam {
	return clientParamFunc(func(b *clientBuilder) error {
		attempts := maxTransportRetries + 1
		b.MaxAttempts = refreshable.New(&attempts)
		return nil
	})
}

// WithUnlimitedRetries sets an unlimited number of retries on transport errors for every request.
// If set, this supersedes any retry limits set with WithMaxRetries.
func WithUnlimitedRetries() ClientParam {
	return clientParamFunc(func(b *clientBuilder) error {
		// max attempts of 0 indicates no limit
		b.MaxAttempts = refreshable.New(new(int))
		return nil
	})
}

// WithDisableRestErrors disables the middleware which sets Do()'s returned
// error to a non-nil value in the case of >= 400 HTTP response.
func WithDisableRestErrors() ClientParam {
	return clientParamFunc(func(b *clientBuilder) error {
		b.ErrorDecoder = nil
		return nil
	})
}

// WithDisableKeepAlives disables keep alives on the http transport
func WithDisableKeepAlives() ClientOrHTTPClientParam {
	return clientOrHTTPClientParamFunc(func(b *httpClientBuilder) error {
		b.TransportParams = refreshable.View(b.TransportParams, func(p refreshingclient.TransportParams) refreshingclient.TransportParams {
			p.DisableKeepAlives = true
			return p
		})
		return nil
	})
}

func WithErrorDecoder(errorDecoder ErrorDecoder) ClientParam {
	return clientParamFunc(func(b *clientBuilder) error {
		b.ErrorDecoder = errorDecoder
		return nil
	})
}

// WithBasicAuth sets the request's Authorization header to use HTTP Basic Authentication with the provided username and
// password.
func WithBasicAuth(user, password string) ClientOrHTTPClientParam {
	return WithInnerMiddleware(MiddlewareFunc(func(req *http.Request, next http.RoundTripper) (*http.Response, error) {
		setBasicAuth(req, user, password)
		return next.RoundTrip(req)
	}))
}

// WithBasicAuthProvider sets the request's Authorization header to use HTTP Basic Authentication.
// The provider is expected to always return a nonempty BasicAuth value, or an error.
func WithBasicAuthProvider(provider BasicAuthProvider) ClientOrHTTPClientParam {
	return WithInnerMiddleware(MiddlewareFunc(func(req *http.Request, next http.RoundTripper) (*http.Response, error) {
		basicAuth, err := provider(req.Context())
		if err != nil {
			return nil, err
		}
		setBasicAuth(req, basicAuth.User, basicAuth.Password)
		return next.RoundTrip(req)
	}))
}

// WithBasicAuthOptionalProvider sets the request's Authorization header to use HTTP Basic Authentication based on the
// return value of the provided BasicAuthOptionalProvider. If the provider returns a non-nil error, if the returned
// BasicAuth value is non-nil then its values are set on the header, while if the returned BasicAuth value is nil then
// no basic authentication header values are set.
func WithBasicAuthOptionalProvider(provider BasicAuthOptionalProvider) ClientOrHTTPClientParam {
	return WithInnerMiddleware(MiddlewareFunc(func(req *http.Request, next http.RoundTripper) (*http.Response, error) {
		basicAuth, err := provider(req.Context())
		if err != nil {
			return nil, err
		}
		if basicAuth != nil {
			setBasicAuth(req, basicAuth.User, basicAuth.Password)
		}
		return next.RoundTrip(req)
	}))
}

// WithRandomURIScoring adds middleware that randomizes the order URIs are prioritized in for each request.
func WithRandomURIScoring() ClientParam {
	return clientParamFunc(func(b *clientBuilder) error {
		b.URIScorerBuilder = func(uris []string) internal.URIScoringMiddleware {
			return internal.NewRandomURIScoringMiddleware(uris, func() int64 {
				return time.Now().UnixNano()
			})
		}
		return nil
	})
}

// WithRendezvousHashURIScoring adds middleware that deterministically routes to URIs based on a header.
func WithRendezvousHashURIScoring(hashHeader string) ClientParam {
	return clientParamFunc(func(b *clientBuilder) error {
		b.URIScorerBuilder = func(uris []string) internal.URIScoringMiddleware {
			return internal.NewRendezvousHashURIScoringMiddleware(uris, hashHeader, func() int64 {
				return time.Now().UnixNano()
			})
		}
		return nil
	})
}
