// Copyright (c) 2026 Palantir Technologies. All rights reserved.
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
	"crypto/tls"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/palantir/conjure-go-runtime/v3/conjure-go-client/httpclient"
	"github.com/palantir/pkg/refreshable/v2"
	"github.com/palantir/pkg/tlsconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v2"
)

func TestTLSKeyExchangeModeYAML(t *testing.T) {
	var config httpclient.ClientConfig
	require.NoError(t, yaml.UnmarshalStrict([]byte("tls-key-exchange-mode: STRICT_PQ\n"), &config))
	require.Equal(t, httpclient.TLSKeyExchangeStrictPQ, config.TLSKeyExchangeMode)

	// The mode is a client-level setting, as in conjure-java-runtime and conjure-rust-runtime, not a security setting.
	require.Error(t, yaml.UnmarshalStrict([]byte("security:\n  tls-key-exchange-mode: STRICT_PQ\n"), &httpclient.ClientConfig{}))
}

func TestServicesConfigTLSKeyExchangeYAML(t *testing.T) {
	var config httpclient.ServicesConfig
	require.NoError(t, yaml.UnmarshalStrict([]byte(`
tls-key-exchange-mode: CLASSICAL
services:
  foo:
    tls-key-exchange-mode: STRICT_PQ
  bar: {}
`), &config))
	require.Equal(t, httpclient.TLSKeyExchangeStrictPQ, config.ClientConfig("foo").TLSKeyExchangeMode)
	require.Equal(t, httpclient.TLSKeyExchangeClassical, config.ClientConfig("bar").TLSKeyExchangeMode)
}

func TestMergeClientConfigTLSKeyExchange(t *testing.T) {
	defaults := httpclient.ClientConfig{TLSKeyExchangeMode: httpclient.TLSKeyExchangeClassical}
	merged := httpclient.MergeClientConfig(httpclient.ClientConfig{}, defaults)
	require.Equal(t, httpclient.TLSKeyExchangeClassical, merged.TLSKeyExchangeMode)

	merged = httpclient.MergeClientConfig(httpclient.ClientConfig{TLSKeyExchangeMode: httpclient.TLSKeyExchangeStrictPQ}, defaults)
	require.Equal(t, httpclient.TLSKeyExchangeStrictPQ, merged.TLSKeyExchangeMode)
}

func TestHTTPClientTLSKeyExchangeConfig(t *testing.T) {
	preferPQ := append(tlsconfig.PQKeyExchangeGroups(), tlsconfig.ClassicalKeyExchangeGroups()...)
	for _, test := range []struct {
		name           string
		mode           httpclient.TLSKeyExchangeMode
		expectedCurves []tls.CurveID
		expectedMin    uint16
	}{
		{"unset", "", preferPQ, tls.VersionTLS12},
		{"PREFER_PQ", httpclient.TLSKeyExchangePreferPQ, preferPQ, tls.VersionTLS12},
		{"STRICT_PQ", httpclient.TLSKeyExchangeStrictPQ, tlsconfig.PQKeyExchangeGroups(), tls.VersionTLS13},
		{"CLASSICAL", httpclient.TLSKeyExchangeClassical, tlsconfig.ClassicalKeyExchangeGroups(), tls.VersionTLS12},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := httpclient.ClientConfig{ServiceName: "test", TLSKeyExchangeMode: test.mode}
			client, err := httpclient.NewHTTPClientWithContext(t.Context(), httpclient.WithConfigForHTTPClient(config))
			require.NoError(t, err)
			clients, err := httpclient.NewHTTPClientFromRefreshableConfig(t.Context(), refreshable.New(config))
			require.NoError(t, err)
			for name, client := range map[string]*http.Client{"static": client, "refreshable": clients.Current()} {
				t.Run(name, func(t *testing.T) {
					config := unwrapTransport(client.Transport).TLSClientConfig
					require.Equal(t, test.expectedCurves, config.CurvePreferences)
					require.Equal(t, test.expectedMin, config.MinVersion)
				})
			}
		})
	}
}

func TestTLSKeyExchangeConfigRefresh(t *testing.T) {
	preferPQ := append(tlsconfig.PQKeyExchangeGroups(), tlsconfig.ClassicalKeyExchangeGroups()...)
	config := httpclient.ClientConfig{ServiceName: "test"}
	configs := refreshable.New(config)
	clients, err := httpclient.NewHTTPClientFromRefreshableConfig(t.Context(), configs)
	require.NoError(t, err)
	require.Equal(t, preferPQ, unwrapTransport(clients.Current().Transport).TLSClientConfig.CurvePreferences)

	config.TLSKeyExchangeMode = httpclient.TLSKeyExchangeStrictPQ
	configs.Update(config)
	require.Equal(t, tlsconfig.PQKeyExchangeGroups(), unwrapTransport(clients.Current().Transport).TLSClientConfig.CurvePreferences)

	// An invalid update is rejected and the previous configuration is retained.
	config.TLSKeyExchangeMode = "STRICT"
	configs.Update(config)
	require.Equal(t, tlsconfig.PQKeyExchangeGroups(), unwrapTransport(clients.Current().Transport).TLSClientConfig.CurvePreferences)

	config.TLSKeyExchangeMode = httpclient.TLSKeyExchangeClassical
	configs.Update(config)
	require.Equal(t, tlsconfig.ClassicalKeyExchangeGroups(), unwrapTransport(clients.Current().Transport).TLSClientConfig.CurvePreferences)
}

func TestTLSKeyExchangeModeErrors(t *testing.T) {
	_, err := httpclient.NewHTTPClientWithContext(t.Context(), httpclient.WithTLSKeyExchangeMode("STRICT"))
	require.ErrorContains(t, err, "unknown TLS key exchange mode")

	_, err = httpclient.NewHTTPClientWithContext(t.Context(), httpclient.WithConfigForHTTPClient(httpclient.ClientConfig{
		TLSKeyExchangeMode: "STRICT",
	}))
	require.ErrorContains(t, err, "unknown TLS key exchange mode")

	_, err = httpclient.NewHTTPClientWithContext(t.Context(), httpclient.WithConfigForHTTPClient(httpclient.ClientConfig{
		Security:           httpclient.SecurityConfig{TLSMaxVersion: new(uint16(tls.VersionTLS12))},
		TLSKeyExchangeMode: httpclient.TLSKeyExchangeStrictPQ,
	}))
	require.ErrorContains(t, err, "STRICT_PQ TLS key exchange mode requires TLS 1.3")

	_, err = httpclient.NewHTTPClientWithContext(t.Context(),
		httpclient.WithTLSConfig(&tls.Config{MaxVersion: tls.VersionTLS12}),
		httpclient.WithTLSKeyExchangeMode(httpclient.TLSKeyExchangeStrictPQ))
	require.ErrorContains(t, err, "STRICT_PQ TLS key exchange mode requires TLS 1.3")

	for name, params := range map[string][]httpclient.HTTPClientParam{
		"WithTLSConfig": {httpclient.WithTLSConfig(&tls.Config{}), httpclient.WithTLSKeyExchangeMode(httpclient.TLSKeyExchangeStrictPQ), httpclient.WithTLSMaxVersion(tls.VersionTLS12)},
		"generated":     {httpclient.WithTLSKeyExchangeMode(httpclient.TLSKeyExchangeStrictPQ), httpclient.WithTLSMaxVersion(tls.VersionTLS12)},
	} {
		t.Run("STRICT_PQ with later TLS 1.2 maximum "+name, func(t *testing.T) {
			_, err := httpclient.NewHTTPClientWithContext(t.Context(), params...)
			require.ErrorContains(t, err, "STRICT_PQ TLS key exchange mode requires TLS 1.3")
		})
	}
}

func TestWithTLSKeyExchangeModeAndWithTLSConfig(t *testing.T) {
	custom := []tls.CurveID{tls.CurveP384}
	original := &tls.Config{MinVersion: tls.VersionTLS12, CurvePreferences: custom}

	t.Run("mode after WithTLSConfig is applied to a copy of the config", func(t *testing.T) {
		client, err := httpclient.NewHTTPClientWithContext(t.Context(),
			httpclient.WithTLSConfig(original),
			httpclient.WithTLSKeyExchangeMode(httpclient.TLSKeyExchangeStrictPQ))
		require.NoError(t, err)
		config := unwrapTransport(client.Transport).TLSClientConfig
		require.Equal(t, tlsconfig.PQKeyExchangeGroups(), config.CurvePreferences)
		require.Equal(t, uint16(tls.VersionTLS13), config.MinVersion)
		require.Equal(t, custom, original.CurvePreferences)
		require.Equal(t, uint16(tls.VersionTLS12), original.MinVersion)
	})
	t.Run("PREFER_PQ after WithTLSConfig applies PQ and classical groups", func(t *testing.T) {
		client, err := httpclient.NewHTTPClientWithContext(t.Context(),
			httpclient.WithTLSConfig(original),
			httpclient.WithTLSKeyExchangeMode(httpclient.TLSKeyExchangePreferPQ))
		require.NoError(t, err)
		preferPQ := append(tlsconfig.PQKeyExchangeGroups(), tlsconfig.ClassicalKeyExchangeGroups()...)
		require.Equal(t, preferPQ, unwrapTransport(client.Transport).TLSClientConfig.CurvePreferences)
	})
	t.Run("STRICT_PQ is not weakened by a later minimum version", func(t *testing.T) {
		for name, params := range map[string][]httpclient.HTTPClientParam{
			"WithTLSConfig": {httpclient.WithTLSConfig(original), httpclient.WithTLSKeyExchangeMode(httpclient.TLSKeyExchangeStrictPQ), httpclient.WithTLSMinVersion(tls.VersionTLS12)},
			"generated":     {httpclient.WithTLSKeyExchangeMode(httpclient.TLSKeyExchangeStrictPQ), httpclient.WithTLSMinVersion(tls.VersionTLS12)},
		} {
			t.Run(name, func(t *testing.T) {
				client, err := httpclient.NewHTTPClientWithContext(t.Context(), params...)
				require.NoError(t, err)
				config := unwrapTransport(client.Transport).TLSClientConfig
				require.Equal(t, tlsconfig.PQKeyExchangeGroups(), config.CurvePreferences)
				require.Equal(t, uint16(tls.VersionTLS13), config.MinVersion)
			})
		}
	})
	t.Run("WithTLSConfig after mode is respected", func(t *testing.T) {
		client, err := httpclient.NewHTTPClientWithContext(t.Context(),
			httpclient.WithTLSKeyExchangeMode(httpclient.TLSKeyExchangeStrictPQ),
			httpclient.WithTLSConfig(original))
		require.NoError(t, err)
		config := unwrapTransport(client.Transport).TLSClientConfig
		require.Equal(t, custom, config.CurvePreferences)
		require.Equal(t, uint16(tls.VersionTLS12), config.MinVersion)
	})
}

func TestWithTLSKeyExchangeModeHandshake(t *testing.T) {
	for _, test := range []struct {
		name             string
		mode             httpclient.TLSKeyExchangeMode
		serverCurves     []tls.CurveID
		serverMaxVersion uint16
		expectedCurve    tls.CurveID
		expectedVersion  uint16
	}{
		{name: "PREFER_PQ negotiates hybrid PQ", mode: httpclient.TLSKeyExchangePreferPQ, expectedCurve: tls.X25519MLKEM768, expectedVersion: tls.VersionTLS13},
		{name: "PREFER_PQ falls back to classical", mode: httpclient.TLSKeyExchangePreferPQ, serverCurves: []tls.CurveID{tls.X25519}, expectedCurve: tls.X25519, expectedVersion: tls.VersionTLS13},
		{name: "PREFER_PQ offers MLKEM1024", mode: httpclient.TLSKeyExchangePreferPQ, serverCurves: []tls.CurveID{tls.MLKEM1024}, expectedCurve: tls.MLKEM1024, expectedVersion: tls.VersionTLS13},
		{name: "STRICT_PQ negotiates hybrid PQ", mode: httpclient.TLSKeyExchangeStrictPQ, expectedCurve: tls.X25519MLKEM768, expectedVersion: tls.VersionTLS13},
		{name: "STRICT_PQ negotiates MLKEM1024", mode: httpclient.TLSKeyExchangeStrictPQ, serverCurves: []tls.CurveID{tls.MLKEM1024}, expectedCurve: tls.MLKEM1024, expectedVersion: tls.VersionTLS13},
		{name: "STRICT_PQ rejects classical-only server", mode: httpclient.TLSKeyExchangeStrictPQ, serverCurves: tlsconfig.ClassicalKeyExchangeGroups()},
		{name: "STRICT_PQ rejects TLS 1.2 server", mode: httpclient.TLSKeyExchangeStrictPQ, serverMaxVersion: tls.VersionTLS12},
		{name: "CLASSICAL negotiates classical", mode: httpclient.TLSKeyExchangeClassical, expectedCurve: tls.X25519, expectedVersion: tls.VersionTLS13},
		{name: "CLASSICAL supports TLS 1.2", mode: httpclient.TLSKeyExchangeClassical, serverMaxVersion: tls.VersionTLS12, expectedCurve: tls.X25519, expectedVersion: tls.VersionTLS12},
		{name: "CLASSICAL rejects PQ-only server", mode: httpclient.TLSKeyExchangeClassical, serverCurves: tlsconfig.PQKeyExchangeGroups()},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			server.TLS = &tls.Config{CurvePreferences: test.serverCurves, MaxVersion: test.serverMaxVersion}
			server.StartTLS()
			defer server.Close()

			caBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
			client, err := httpclient.NewClientWithContext(t.Context(),
				httpclient.WithBaseURLs([]string{server.URL}),
				httpclient.WithTLSCABytes(refreshable.New([][]byte{caBytes})),
				httpclient.WithTLSKeyExchangeMode(test.mode),
				httpclient.WithMaxRetries(0),
			)
			require.NoError(t, err)
			resp, err := client.Get(t.Context())
			if test.expectedCurve == 0 {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, test.expectedVersion, resp.TLS.Version)
			assert.Equal(t, test.expectedCurve, resp.TLS.CurveID)
		})
	}
}
