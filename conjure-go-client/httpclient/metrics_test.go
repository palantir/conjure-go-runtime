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

package httpclient_test

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/palantir/conjure-go-runtime/v3/conjure-go-client/httpclient"
	"github.com/palantir/pkg/metrics"
	"github.com/palantir/pkg/tlsconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeTagsProviderFunc struct {
	key, val string
}

func (ftpf fakeTagsProviderFunc) Tags(_ *http.Request, _ *http.Response, _ error) metrics.Tags {
	return metrics.Tags{
		metrics.MustNewTag(ftpf.key, ftpf.val),
	}
}

func TestRoundTripperWithMetrics(t *testing.T) {
	testMethods := []string{
		"GET",
		"PUT",
		"POST",
		"PATCH",
		"DELETE",
	}

	testProviders := []struct {
		name          string
		tagsProviders []httpclient.TagsProvider
		expectedTags  metrics.Tags
	}{
		{
			name: "with custom tag",
			tagsProviders: []httpclient.TagsProvider{
				fakeTagsProviderFunc{
					key: "foo",
					val: "bar",
				},
			},
			expectedTags: metrics.Tags{
				metrics.MustNewTag("foo", "bar"),
			},
		},
		{
			name: "with many custom tags",
			tagsProviders: []httpclient.TagsProvider{
				fakeTagsProviderFunc{
					key: "foo",
					val: "bar",
				},
				fakeTagsProviderFunc{
					key: "bar",
					val: "baz",
				},
			},
			expectedTags: metrics.Tags{
				metrics.MustNewTag("foo", "bar"),
				metrics.MustNewTag("bar", "baz"),
			},
		},
		{
			name:          "without custom tags",
			tagsProviders: nil,
			expectedTags:  nil,
		},
	}

	testStatusCode := map[int]string{
		200: "2xx",
		500: "5xx",
		// statusCode 0: no server is stood up, so the request hits a closed port (see below).
		0: "connection_error",
	}

	rpcNamesAndExpectedTags := map[string]string{
		"MethodName": "MethodName",
		"":           "RPCMethodNameMissing",
		// This is silly, but we want to trigger an error in tag creation. However right now the only validation that is not broken in the length check
		"fdsafdasfdsafdsafdsafdfasfdsafdasfdsafdsafdsafdfasfdsafdasfdsafdsafdsafdfasfdsafdasfdsafdsafdsafdfasfdsafdasfdsafdsafdsafdfasfdsafdasfdsafdsafdsafdfasfdsafdasfdsafdsafdsafdfasfdsafdasfdsafdsafdsafdfasfdsafdasfdsafdsafdsafdfasfdsafdasfdsafdsafdsafdfas": "RPCMethodNameInvalid",
	}

	test := func(t *testing.T, method string, tagsProviders []httpclient.TagsProvider, statusCode int, statusFamily string, customTags metrics.Tags, getRpcNameAndExpectedTag func() (string, string)) {
		rootRegistry := metrics.NewRootMetricsRegistry()
		ctx := metrics.WithRegistry(context.Background(), rootRegistry)

		// create server
		var serverURLstr string
		if statusCode > 0 {
			server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				rw.WriteHeader(statusCode)
			}))
			defer server.Close()
			serverURLstr = server.URL
		} else {
			// Bind then immediately close a loopback listener so the request
			// deterministically fails with "connection refused".
			ln, lerr := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, lerr)
			serverURLstr = "http://" + ln.Addr().String()
			require.NoError(t, ln.Close())
		}

		// create client
		client, err := httpclient.NewClient(
			httpclient.WithHTTPTimeout(5*time.Second),
			httpclient.WithServiceName("my-service"),
			httpclient.WithMetrics(tagsProviders...),
			httpclient.WithBaseURLs([]string{serverURLstr}),
			httpclient.WithMaxRetries(0))
		require.NoError(t, err)

		rpcMethodName, expectedMethodNameTag := getRpcNameAndExpectedTag()
		// do request
		_, err = client.Do(ctx, httpclient.WithRequestMethod(method), httpclient.WithRPCMethodName(rpcMethodName))
		if statusCode < 200 || statusCode > 299 {
			assert.Error(t, err)
		} else {
			assert.NoError(t, err)
		}

		// assert metrics exist in registry
		var metricName string
		var metricTags metrics.Tags
		rootRegistry.Each(func(name string, tags metrics.Tags, _ metrics.MetricVal) {
			metricName = name
			metricTags = tags
		})
		assert.Equal(t, "client.response", metricName)
		expectedTags := append(
			customTags,
			metrics.MustNewTag("method", method),
			metrics.MustNewTag("family", statusFamily),
			metrics.MustNewTag("service-name", "my-service"),
			metrics.MustNewTag("method-name", expectedMethodNameTag))
		assert.Equal(t, expectedTags.ToMap(), metricTags.ToMap())
	}
	for _, testMethod := range testMethods {
		t.Run(testMethod, func(t *testing.T) {
			for _, testProvider := range testProviders {
				t.Run(testProvider.name, func(t *testing.T) {
					for testStatusCode, testStatusFamily := range testStatusCode {
						t.Run(fmt.Sprintf("%d", testStatusCode), func(t *testing.T) {
							for rpcName, expectedTagValue := range rpcNamesAndExpectedTags {
								t.Run(rpcName, func(t *testing.T) {
									test(t,
										testMethod,
										testProvider.tagsProviders,
										testStatusCode,
										testStatusFamily,
										testProvider.expectedTags,
										func() (string, string) { return rpcName, expectedTagValue },
									)
								})
							}
						})
					}
				})
			}
		})
	}
}

func TestMetricsMiddleware_HTTPClient(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()

	rootRegistry := metrics.NewRootMetricsRegistry()
	ctx := metrics.WithRegistry(context.Background(), rootRegistry)

	client, err := httpclient.NewHTTPClient(httpclient.WithServiceName("test-service"), httpclient.WithMetrics())
	require.NoError(t, err)

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	require.NoError(t, err)
	req = req.WithContext(httpclient.ContextWithRPCMethodName(ctx, "test-endpoint"))

	_, err = client.Do(req)
	require.NoError(t, err)

	found := false
	rootRegistry.Each(func(name string, tags metrics.Tags, value metrics.MetricVal) {
		if name != "client.response" {
			return
		}
		found = true
		expectedTags := map[metrics.Tag]struct{}{
			metrics.MustNewTag("family", "4xx"):                {},
			metrics.MustNewTag("method", "get"):                {},
			metrics.MustNewTag("method-name", "test-endpoint"): {},
			metrics.MustNewTag("service-name", "test-service"): {},
		}
		assert.Equal(t, expectedTags, tags.ToSet())
	})
	assert.True(t, found, "did not find client.response metric")
}

func TestMetricsMiddleware_ClientTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(time.Second)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	rootRegistry := metrics.NewRootMetricsRegistry()
	ctx := metrics.WithRegistry(context.Background(), rootRegistry)

	client, err := httpclient.NewClient(
		httpclient.WithBaseURLs([]string{srv.URL}),
		httpclient.WithTLSInsecureSkipVerify(),
		httpclient.WithServiceName("test-service"),
		httpclient.WithHTTPTimeout(time.Millisecond),
		httpclient.WithMetrics())
	require.NoError(t, err)

	_, err = client.Get(ctx, httpclient.WithRPCMethodName("test-endpoint"))
	require.Error(t, err)
	// The error message changed in newer Go versions
	require.True(t, strings.Contains(err.Error(), "Client.Timeout exceeded while awaiting headers") ||
		strings.Contains(err.Error(), "context deadline exceeded"),
		"Expected timeout error, got: %s", err.Error())

	found := false
	rootRegistry.Each(func(name string, tags metrics.Tags, value metrics.MetricVal) {
		if name != "client.response" {
			return
		}
		found = true
		expectedTags := map[metrics.Tag]struct{}{
			metrics.MustNewTag("family", "timeout"):            {},
			metrics.MustNewTag("method", "get"):                {},
			metrics.MustNewTag("method-name", "test-endpoint"): {},
			metrics.MustNewTag("service-name", "test-service"): {},
		}
		assert.Equal(t, expectedTags, tags.ToSet(), "expected timeout tags for %v", err)
	})
	assert.True(t, found, "did not find client.response metric")
}

func TestMetricsMiddleware_ContextCanceled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(200)
	}))
	defer srv.Close()

	rootRegistry := metrics.NewRootMetricsRegistry()
	ctx := metrics.WithRegistry(context.Background(), rootRegistry)
	ctx, cancel := context.WithCancel(ctx)
	cancel()

	client, err := httpclient.NewClient(
		httpclient.WithBaseURLs([]string{srv.URL}),
		httpclient.WithTLSInsecureSkipVerify(),
		httpclient.WithServiceName("test-service"),
		httpclient.WithMetrics())
	require.NoError(t, err)

	_, err = client.Get(ctx, httpclient.WithRPCMethodName("test-endpoint"))
	require.EqualError(t, err, "httpclient request failed: context canceled")

	found := false
	rootRegistry.Each(func(name string, tags metrics.Tags, value metrics.MetricVal) {
		if name != "client.response" {
			return
		}
		found = true
		expectedTags := map[metrics.Tag]struct{}{
			metrics.MustNewTag("family", "timeout"):            {},
			metrics.MustNewTag("method", "get"):                {},
			metrics.MustNewTag("method-name", "test-endpoint"): {},
			metrics.MustNewTag("service-name", "test-service"): {},
		}
		assert.Equal(t, expectedTags, tags.ToSet(), "expected timeout tags for %v", err)
	})
	assert.True(t, found, "did not find client.response metric")
}

func TestMetricsMiddleware_TLSVerifyError(t *testing.T) {
	// NewTLSServer uses a self-signed cert that the client does not trust, so
	// certificate verification fails during the handshake.
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()

	rootRegistry := metrics.NewRootMetricsRegistry()
	ctx := metrics.WithRegistry(context.Background(), rootRegistry)

	client, err := httpclient.NewClient(
		httpclient.WithBaseURLs([]string{srv.URL}),
		httpclient.WithServiceName("test-service"),
		httpclient.WithMetrics(),
		httpclient.WithMaxRetries(0))
	require.NoError(t, err)

	_, err = client.Get(ctx, httpclient.WithRPCMethodName("test-endpoint"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "tls: failed to verify certificate")

	found := false
	rootRegistry.Each(func(name string, tags metrics.Tags, value metrics.MetricVal) {
		if name != "client.response" {
			return
		}
		found = true
		expectedTags := map[metrics.Tag]struct{}{
			metrics.MustNewTag("family", "tls_verify_error"):   {},
			metrics.MustNewTag("method", "get"):                {},
			metrics.MustNewTag("method-name", "test-endpoint"): {},
			metrics.MustNewTag("service-name", "test-service"): {},
		}
		assert.Equal(t, expectedTags, tags.ToSet(), "expected tls_verify_error tags for %v", err)
	})
	assert.True(t, found, "did not find client.response metric")
}

func TestMetricsMiddleware_ConnectionError(t *testing.T) {
	// Bind a loopback listener then immediately close it so the port refuses connections.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())

	rootRegistry := metrics.NewRootMetricsRegistry()
	ctx := metrics.WithRegistry(context.Background(), rootRegistry)

	client, err := httpclient.NewClient(
		httpclient.WithBaseURLs([]string{"http://" + addr}),
		httpclient.WithServiceName("test-service"),
		httpclient.WithMetrics(),
		httpclient.WithMaxRetries(0))
	require.NoError(t, err)

	_, err = client.Get(ctx, httpclient.WithRPCMethodName("test-endpoint"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "connection refused")

	found := false
	rootRegistry.Each(func(name string, tags metrics.Tags, value metrics.MetricVal) {
		if name != "client.response" {
			return
		}
		found = true
		expectedTags := map[metrics.Tag]struct{}{
			metrics.MustNewTag("family", "connection_error"):   {},
			metrics.MustNewTag("method", "get"):                {},
			metrics.MustNewTag("method-name", "test-endpoint"): {},
			metrics.MustNewTag("service-name", "test-service"): {},
		}
		assert.Equal(t, expectedTags, tags.ToSet(), "expected connection_error tags for %v", err)
	})
	assert.True(t, found, "did not find client.response metric")
}

func TestMetricsMiddleware_SuccessfulTLSHandshake(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()

	rootRegistry := metrics.NewRootMetricsRegistry()
	ctx := metrics.WithRegistry(context.Background(), rootRegistry)
	tlsConf, err := tlsconfig.NewClientConfig(tlsconfig.ClientRootCAs(tlsconfig.CertPoolFromCerts(srv.Certificate())))
	require.NoError(t, err)
	client, err := httpclient.NewHTTPClient(httpclient.WithServiceName("test-service"), httpclient.WithMetrics(), httpclient.WithTLSConfig(tlsConf))
	require.NoError(t, err)

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	require.NoError(t, err)
	req = req.WithContext(httpclient.ContextWithRPCMethodName(ctx, "test-endpoint"))

	_, err = client.Do(req)
	require.NoError(t, err)

	attempt := false
	success := false
	failure := false
	rootRegistry.Each(func(name string, tags metrics.Tags, value metrics.MetricVal) {
		tagMap := tags.ToMap()
		switch name {
		case httpclient.MetricTLSHandshakeAttempt:
			attempt = true
			svcName, ok := tagMap[httpclient.MetricTagServiceName]
			assert.True(t, ok)
			assert.Equal(t, svcName, "test-service")
		case httpclient.MetricTLSHandshakeFailure:
			failure = true
		case httpclient.MetricTLSHandshake:
			success = true
			svcName, ok := tagMap[httpclient.MetricTagServiceName]
			assert.True(t, ok)
			assert.Equal(t, svcName, "test-service")
			_, ok = tagMap[httpclient.CipherTagKey]
			assert.True(t, ok)
			_, ok = tagMap[httpclient.TLSVersionTagKey]
			assert.True(t, ok)
			_, ok = tagMap[httpclient.NextProtocolTagKey]
			assert.True(t, ok)
		}
	})
	assert.True(t, attempt, "no tls handshake attempt registered")
	assert.True(t, success, "no successful tls handshake attempt registered")
	assert.False(t, failure, "failed tls handshake attempt registered")
}

func TestMetricsMiddleware_TLSHandshakeKeyExchange(t *testing.T) {
	rsaKeyExchangeSuites := []uint16{tls.TLS_RSA_WITH_AES_128_GCM_SHA256}
	for _, tc := range []struct {
		name            string
		serverTLSConfig *tls.Config
		configureClient func(*tls.Config)
		expectedKex     string
	}{
		{
			name:            "default uses hybrid post-quantum key exchange",
			configureClient: func(*tls.Config) {},
			expectedKex:     "x25519mlkem768",
		},
		{
			name: "classical curve",
			configureClient: func(conf *tls.Config) {
				conf.CurvePreferences = []tls.CurveID{tls.X25519}
			},
			expectedKex: "x25519",
		},
		{
			name: "TLS 1.2 ECDHE",
			configureClient: func(conf *tls.Config) {
				conf.MaxVersion = tls.VersionTLS12
			},
			expectedKex: "x25519",
		},
		{
			name:            "TLS 1.2 RSA key exchange",
			serverTLSConfig: &tls.Config{CipherSuites: rsaKeyExchangeSuites},
			configureClient: func(conf *tls.Config) {
				conf.MaxVersion = tls.VersionTLS12
				conf.CipherSuites = rsaKeyExchangeSuites
			},
			expectedKex: "rsa",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewUnstartedServer(http.NotFoundHandler())
			srv.TLS = tc.serverTLSConfig
			srv.StartTLS()
			defer srv.Close()

			rootRegistry := metrics.NewRootMetricsRegistry()
			ctx := metrics.WithRegistry(context.Background(), rootRegistry)
			tlsConf, err := tlsconfig.NewClientConfig(tlsconfig.ClientRootCAs(tlsconfig.CertPoolFromCerts(srv.Certificate())))
			require.NoError(t, err)
			tc.configureClient(tlsConf)
			client, err := httpclient.NewHTTPClient(httpclient.WithServiceName("test-service"), httpclient.WithMetrics(), httpclient.WithTLSConfig(tlsConf))
			require.NoError(t, err)

			req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
			require.NoError(t, err)
			req = req.WithContext(httpclient.ContextWithRPCMethodName(ctx, "test-endpoint"))

			_, err = client.Do(req)
			require.NoError(t, err)

			success := false
			rootRegistry.Each(func(name string, tags metrics.Tags, value metrics.MetricVal) {
				if name == httpclient.MetricTLSHandshake {
					success = true
					// pkg/metrics lowercases tag keys that contain uppercase characters.
					assert.Equal(t, tc.expectedKex, tags.ToMap()["keyexchange"])
				}
			})
			assert.True(t, success, "no successful tls handshake attempt registered")
		})
	}
}

func TestMetricsMiddleware_FailedTLSHandshake(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()

	rootRegistry := metrics.NewRootMetricsRegistry()
	ctx := metrics.WithRegistry(context.Background(), rootRegistry)
	client, err := httpclient.NewHTTPClient(httpclient.WithServiceName("test-service"), httpclient.WithMetrics())
	require.NoError(t, err)

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	require.NoError(t, err)
	req = req.WithContext(httpclient.ContextWithRPCMethodName(ctx, "test-endpoint"))

	_, err = client.Do(req)
	require.Error(t, err)

	attempt := false
	success := false
	failure := false
	rootRegistry.Each(func(name string, tags metrics.Tags, value metrics.MetricVal) {
		tagMap := tags.ToMap()
		switch name {
		case httpclient.MetricTLSHandshakeAttempt:
			attempt = true
			svcName, ok := tagMap[httpclient.MetricTagServiceName]
			assert.True(t, ok)
			assert.Equal(t, svcName, "test-service")
		case httpclient.MetricTLSHandshakeFailure:
			failure = true
			svcName, ok := tagMap[httpclient.MetricTagServiceName]
			assert.True(t, ok)
			assert.Equal(t, svcName, "test-service")
		case httpclient.MetricTLSHandshake:
			success = true
		}
	})
	assert.True(t, attempt, "no tls handshake attempt registered")
	assert.False(t, success, "successful tls handshake attempt registered")
	assert.True(t, failure, "no failed tls handshake attempt registered")
}

func TestMetricsMiddleware_InFlightRequests(t *testing.T) {
	rootRegistry := metrics.NewRootMetricsRegistry()
	ctx := metrics.WithRegistry(context.Background(), rootRegistry)
	serviceNameTag := metrics.MustNewTag("service-name", "test-service")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clientMetric := rootRegistry.Counter(httpclient.MetricRequestInFlight, serviceNameTag).Count()
		assert.Equal(t, int64(1), clientMetric, "%s should be nonzero during a request", httpclient.MetricRequestInFlight)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	client, err := httpclient.NewClient(
		httpclient.WithBaseURLs([]string{srv.URL}),
		httpclient.WithServiceName("test-service"),
		httpclient.WithMetrics())
	require.NoError(t, err)

	_, err = client.Get(ctx)
	require.NoError(t, err)
	newConnsMetric := rootRegistry.Counter(httpclient.MetricConnCreate, httpclient.MetricTagConnectionNew, serviceNameTag)
	reusedConnsMetric := rootRegistry.Counter(httpclient.MetricConnCreate, httpclient.MetricTagConnectionReused, serviceNameTag)
	assert.Equal(t, int64(1), newConnsMetric.Count(), "%s|reused:false should be 1 after a request", httpclient.MetricConnCreate)
	assert.Equal(t, int64(0), reusedConnsMetric.Count(), "%s|reused:true should be 0 after the first request", httpclient.MetricConnCreate)

	// do the request a second time to assert the connection is reused
	_, err = client.Get(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), newConnsMetric.Count(), "%s|reused:false should be 1 after a second request due to reuse", httpclient.MetricConnCreate)
	assert.Equal(t, int64(1), reusedConnsMetric.Count(), "%s|reused:true should be 1 after a request", httpclient.MetricConnCreate)

	clientMetric := rootRegistry.Counter(httpclient.MetricRequestInFlight, serviceNameTag)
	assert.Equal(t, int64(0), clientMetric.Count(), "%s should be zero after a request", httpclient.MetricRequestInFlight)
}
