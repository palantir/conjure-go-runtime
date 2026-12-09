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
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
	"syscall"
	"time"

	"github.com/palantir/conjure-go-runtime/v3/conjure-go-client/httpclient/internal/refreshingclient"
	"github.com/palantir/pkg/metrics"
	"github.com/palantir/pkg/refreshable/v2"
	werror "github.com/palantir/witchcraft-go-error"
)

const (
	MetricTagServiceName = "service-name"
	metricClientResponse = "client.response"
	metricTagFamily      = "family"
	metricTagMethod      = "method"
	metricRPCMethodName  = "method-name"

	MetricTLSHandshakeAttempt = "tls.handshake.attempt"
	MetricTLSHandshakeFailure = "tls.handshake.failure"
	MetricTLSHandshake        = "tls.handshake"
	MetricTLS12Fallback       = "tls.handshake.tls12fallback"
	CipherTagKey              = "cipher"
	NextProtocolTagKey        = "next_protocol"
	TLSVersionTagKey          = "tls_version"
	KeyExchangeTagKey         = "keyexchange"

	MetricConnCreate      = "client.connection.create" // monotonic counter of each new request, tagged with reused:true or reused:false
	MetricRequestInFlight = "client.request.in-flight"
)

var (
	MetricTagConnectionNew    = metrics.MustNewTag("reused", "false")
	MetricTagConnectionReused = metrics.MustNewTag("reused", "true")

	metricTagFamily1xx        = metrics.MustNewTag(metricTagFamily, "1xx")
	metricTagFamily2xx        = metrics.MustNewTag(metricTagFamily, "2xx")
	metricTagFamily3xx        = metrics.MustNewTag(metricTagFamily, "3xx")
	metricTagFamily4xx        = metrics.MustNewTag(metricTagFamily, "4xx")
	metricTagFamily5xx        = metrics.MustNewTag(metricTagFamily, "5xx")
	metricTagFamilyOther      = metrics.MustNewTag(metricTagFamily, "other")
	metricTagFamilyTimeout    = metrics.MustNewTag(metricTagFamily, "timeout")
	metricTagFamilyTLSVerify  = metrics.MustNewTag(metricTagFamily, "tls_verify_error")
	metricTagFamilyDNS        = metrics.MustNewTag(metricTagFamily, "dns_error")
	metricTagFamilyConnection = metrics.MustNewTag(metricTagFamily, "connection_error")

	// keyExchangeTags holds a precomputed tag for each value returned by KeyExchangeName so that tags are not
	// constructed on every handshake.
	keyExchangeTags = map[string]metrics.Tag{
		keyExchangeNameSecP256r1:          metrics.MustNewTag(KeyExchangeTagKey, keyExchangeNameSecP256r1),
		keyExchangeNameSecP384r1:          metrics.MustNewTag(KeyExchangeTagKey, keyExchangeNameSecP384r1),
		keyExchangeNameSecP521r1:          metrics.MustNewTag(KeyExchangeTagKey, keyExchangeNameSecP521r1),
		keyExchangeNameX25519:             metrics.MustNewTag(KeyExchangeTagKey, keyExchangeNameX25519),
		keyExchangeNameX25519MLKEM768:     metrics.MustNewTag(KeyExchangeTagKey, keyExchangeNameX25519MLKEM768),
		keyExchangeNameSecP256r1MLKEM768:  metrics.MustNewTag(KeyExchangeTagKey, keyExchangeNameSecP256r1MLKEM768),
		keyExchangeNameSecP384r1MLKEM1024: metrics.MustNewTag(KeyExchangeTagKey, keyExchangeNameSecP384r1MLKEM1024),
		keyExchangeNameMLKEM1024:          metrics.MustNewTag(KeyExchangeTagKey, keyExchangeNameMLKEM1024),
		keyExchangeNameRSA:                metrics.MustNewTag(KeyExchangeTagKey, keyExchangeNameRSA),
		keyExchangeNameNone:               metrics.MustNewTag(KeyExchangeTagKey, keyExchangeNameNone),
		keyExchangeNameUnknown:            metrics.MustNewTag(KeyExchangeTagKey, keyExchangeNameUnknown),
	}
	keyExchangeTagUnknown = keyExchangeTags[keyExchangeNameUnknown]
)

// A TagsProvider returns metrics tags based on an http round trip.
// The 'error' argument is that returned from the request (if any).
type TagsProvider interface {
	Tags(*http.Request, *http.Response, error) metrics.Tags
}

// TagsProviderFunc is a convenience type that implements TagsProvider.
type TagsProviderFunc func(*http.Request, *http.Response, error) metrics.Tags

func (f TagsProviderFunc) Tags(req *http.Request, resp *http.Response, respErr error) metrics.Tags {
	return f(req, resp, respErr)
}

type StaticTagsProvider metrics.Tags

func (s StaticTagsProvider) Tags(_ *http.Request, _ *http.Response, _ error) metrics.Tags {
	return metrics.Tags(s)
}

// MetricsMiddleware updates the "client.response" timer metric on every request.
// By default, metrics are tagged with 'service-name', 'method', and 'family' (of the
// status code). This metric name and tag set matches http-remoting's DefaultHostMetrics:
// https://github.com/palantir/http-remoting/blob/develop/okhttp-clients/src/main/java/com/palantir/remoting3/okhttp/DefaultHostMetrics.java
func MetricsMiddleware(serviceName string, tagProviders ...TagsProvider) (Middleware, error) {
	refreshableName := refreshable.New(serviceName)
	return newMetricsMiddleware(refreshableName, tagProviders, nil), nil
}

func newMetricsMiddleware(serviceName refreshable.Refreshable[string], tagProviders []TagsProvider, disabled refreshable.Refreshable[bool]) Middleware {
	return &metricsMiddleware{
		Disabled:    disabled,
		ServiceName: serviceName,
		Tags: append(
			tagProviders,
			TagsProviderFunc(tagStatusFamily),
			TagsProviderFunc(tagRequestMethod),
			TagsProviderFunc(tagRequestMethodName),
		),
	}
}

type metricsMiddleware struct {
	Disabled    refreshable.Refreshable[bool]
	ServiceName refreshable.Refreshable[string]
	Tags        []TagsProvider
}

// RoundTrip will emit counter and timer metrics with the name 'mariner.k8sClient.request'
// and k8s for API group, API version, namespace, resource kind, request method, and response status code.
func (h *metricsMiddleware) RoundTrip(req *http.Request, next http.RoundTripper) (*http.Response, error) {
	if h.Disabled != nil && h.Disabled.Current() {
		// If we have a Disabled refreshable and it is true, no-op.
		return next.RoundTrip(req)
	}
	serviceNameTag := metrics.NewTagWithFallbackValue(MetricTagServiceName, h.ServiceName.Current(), "unknown")
	registry := metrics.FromContext(req.Context())

	registry.Counter(MetricRequestInFlight, serviceNameTag).Inc(1)
	start := time.Now()
	tlsMetricsContext := h.tlsTraceContext(req.Context(), registry, serviceNameTag)
	tlsMetricsContext = refreshingclient.WithTLSFallbackReporter(tlsMetricsContext, func() {
		registry.Meter(MetricTLS12Fallback, serviceNameTag).Mark(1)
	})
	resp, err := next.RoundTrip(req.WithContext(tlsMetricsContext))
	duration := time.Since(start)
	registry.Counter(MetricRequestInFlight, serviceNameTag).Dec(1)

	tags := []metrics.Tag{serviceNameTag}
	for _, tagProvider := range h.Tags {
		tags = append(tags, tagProvider.Tags(req, resp, err)...)
	}

	registry.Timer(metricClientResponse, tags...).Update(duration / time.Microsecond)
	return resp, err
}

func tagStatusFamily(_ *http.Request, resp *http.Response, respErr error) metrics.Tags {
	rootErr := werror.RootCause(respErr)
	switch {
	case isDNSError(rootErr):
		return metrics.Tags{metricTagFamilyDNS}
	case isTimeoutError(rootErr):
		return metrics.Tags{metricTagFamilyTimeout}
	case isTLSVerifyError(rootErr):
		return metrics.Tags{metricTagFamilyTLSVerify}
	case isConnectionError(rootErr):
		return metrics.Tags{metricTagFamilyConnection}
	case resp == nil, resp.StatusCode < 100, resp.StatusCode > 599:
		return metrics.Tags{metricTagFamilyOther}
	case resp.StatusCode < 200:
		return metrics.Tags{metricTagFamily1xx}
	case resp.StatusCode < 300:
		return metrics.Tags{metricTagFamily2xx}
	case resp.StatusCode < 400:
		return metrics.Tags{metricTagFamily3xx}
	case resp.StatusCode < 500:
		return metrics.Tags{metricTagFamily4xx}
	case resp.StatusCode < 600:
		return metrics.Tags{metricTagFamily5xx}
	}
	// unreachable
	return metrics.Tags{}
}

func tagRequestMethod(req *http.Request, _ *http.Response, _ error) metrics.Tags {
	return metrics.Tags{metrics.MustNewTag(metricTagMethod, req.Method)}
}

func tagRequestMethodName(req *http.Request, _ *http.Response, _ error) metrics.Tags {
	rpcMethodName := getRPCMethodName(req.Context())
	if rpcMethodName == "" {
		return metrics.Tags{metrics.MustNewTag(metricRPCMethodName, "RPCMethodNameMissing")}
	}
	tag, err := metrics.NewTag(metricRPCMethodName, rpcMethodName)
	if err == nil {
		return metrics.Tags{tag}
	}
	return metrics.Tags{metrics.MustNewTag(metricRPCMethodName, "RPCMethodNameInvalid")}
}

func (h *metricsMiddleware) tlsTraceContext(ctx context.Context, registry metrics.Registry, serviceNameTag metrics.Tag) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Reused {
				registry.Counter(MetricConnCreate, serviceNameTag, MetricTagConnectionReused).Inc(1)
			} else {
				registry.Counter(MetricConnCreate, serviceNameTag, MetricTagConnectionNew).Inc(1)
			}
		},
		TLSHandshakeStart: func() {
			registry.Meter(MetricTLSHandshakeAttempt, serviceNameTag).Mark(1)
		},
		TLSHandshakeDone: func(state tls.ConnectionState, err error) {
			tags := []metrics.Tag{serviceNameTag}
			cipherSuite := tls.CipherSuiteName(state.CipherSuite)
			if cipherSuite != "" {
				tags = append(tags, metrics.MustNewTag(CipherTagKey, cipherSuite))
			}
			if state.NegotiatedProtocol != "" {
				tags = append(tags, metrics.MustNewTag(NextProtocolTagKey, state.NegotiatedProtocol))
			}
			if tlsVersion := tlsVersionString(state.Version); tlsVersion != "" {
				tags = append(tags, metrics.MustNewTag(TLSVersionTagKey, tlsVersion))
			}
			if err != nil {
				registry.Meter(MetricTLSHandshakeFailure, tags...).Mark(1)
			} else {
				// Only successful handshakes are tagged because failed handshakes have no negotiated key exchange.
				tags = append(tags, keyExchangeTag(state))
				registry.Meter(MetricTLSHandshake, tags...).Mark(1)
			}
		},
	})
}

// keyExchangeTag returns the precomputed key exchange tag for the connection.
func keyExchangeTag(state tls.ConnectionState) metrics.Tag {
	if tag, ok := keyExchangeTags[KeyExchangeName(state)]; ok {
		return tag
	}
	return keyExchangeTagUnknown
}

func tlsVersionString(version uint16) string {
	switch version {
	case tls.VersionTLS10:
		return "TLS10"
	case tls.VersionTLS11:
		return "TLS11"
	case tls.VersionTLS12:
		return "TLS12"
	case tls.VersionTLS13:
		return "TLS13"
	}
	return ""
}

func isTimeoutError(rootErr error) bool {
	if rootErr == nil {
		return false
	}
	if nerr, ok := errors.AsType[net.Error](rootErr); ok && nerr.Timeout() {
		return true
	}
	if errors.Is(rootErr, context.Canceled) || errors.Is(rootErr, context.DeadlineExceeded) {
		return true
	}
	// N.B. the http package does not expose these error types
	if rootErr.Error() == "net/http: request canceled" || rootErr.Error() == "net/http: request canceled while waiting for connection" {
		return true
	}
	return false
}

// isTLSVerifyError reports whether respErr was caused by a failure to verify the
// server's TLS certificate (untrusted CA, hostname mismatch, expired cert, etc.).
func isTLSVerifyError(rootErr error) bool {
	var cve *tls.CertificateVerificationError
	return errors.As(rootErr, &cve)
}

// isDNSError reports whether the host could not be resolved. Checked before
// isTimeoutError: a resolver timeout is a *net.DNSError whose Timeout() is true, so
// without this ordering it would be counted as a generic timeout instead of DNS.
func isDNSError(rootErr error) bool {
	var dnsErr *net.DNSError
	return errors.As(rootErr, &dnsErr)
}

func isConnectionError(rootErr error) bool {
	return errors.Is(rootErr, syscall.ECONNREFUSED) ||
		errors.Is(rootErr, syscall.ECONNRESET) ||
		errors.Is(rootErr, syscall.ECONNABORTED) ||
		errors.Is(rootErr, syscall.EHOSTUNREACH) ||
		errors.Is(rootErr, syscall.ENETUNREACH) ||
		errors.Is(rootErr, syscall.EPIPE)
}
