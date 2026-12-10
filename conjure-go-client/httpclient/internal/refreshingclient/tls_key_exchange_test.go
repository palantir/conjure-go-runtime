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

package refreshingclient

import (
	"crypto/tls"
	"testing"

	"github.com/palantir/pkg/tlsconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyTLSKeyExchangeMode(t *testing.T) {
	custom := []tls.CurveID{tls.CurveP384}
	preferPQ := append(tlsconfig.PQKeyExchangeGroups(), tlsconfig.ClassicalKeyExchangeGroups()...)
	for _, test := range []struct {
		name           string
		mode           string
		config         *tls.Config
		expectedCurves []tls.CurveID
		expectedMin    uint16
		expectedErr    string
	}{
		{name: "empty uses PQ and classical groups", config: &tls.Config{MinVersion: tls.VersionTLS12, CurvePreferences: custom}, expectedCurves: preferPQ, expectedMin: tls.VersionTLS12},
		{name: "PREFER_PQ uses PQ and classical groups", mode: TLSKeyExchangePreferPQ, config: &tls.Config{MinVersion: tls.VersionTLS12, CurvePreferences: custom}, expectedCurves: preferPQ, expectedMin: tls.VersionTLS12},
		{name: "STRICT_PQ", mode: TLSKeyExchangeStrictPQ, config: &tls.Config{MinVersion: tls.VersionTLS12}, expectedCurves: tlsconfig.PQKeyExchangeGroups(), expectedMin: tls.VersionTLS13},
		{name: "STRICT_PQ with unset minimum", mode: TLSKeyExchangeStrictPQ, config: &tls.Config{}, expectedCurves: tlsconfig.PQKeyExchangeGroups(), expectedMin: tls.VersionTLS13},
		{name: "STRICT_PQ with TLS 1.3 maximum", mode: TLSKeyExchangeStrictPQ, config: &tls.Config{MaxVersion: tls.VersionTLS13}, expectedCurves: tlsconfig.PQKeyExchangeGroups(), expectedMin: tls.VersionTLS13},
		{name: "STRICT_PQ with TLS 1.2 maximum", mode: TLSKeyExchangeStrictPQ, config: &tls.Config{MaxVersion: tls.VersionTLS12}, expectedErr: "STRICT_PQ TLS key exchange mode requires TLS 1.3"},
		{name: "CLASSICAL", mode: TLSKeyExchangeClassical, config: &tls.Config{MinVersion: tls.VersionTLS12}, expectedCurves: tlsconfig.ClassicalKeyExchangeGroups(), expectedMin: tls.VersionTLS12},
		{name: "unknown", mode: "prefer_pq", config: &tls.Config{}, expectedErr: "unknown TLS key exchange mode"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ApplyTLSKeyExchangeMode(test.config, test.mode)
			if test.expectedErr != "" {
				require.ErrorContains(t, err, test.expectedErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.expectedCurves, test.config.CurvePreferences)
			assert.Equal(t, test.expectedMin, test.config.MinVersion)
		})
	}
}

func TestNewTLSConfigKeyExchangeMode(t *testing.T) {
	config, err := NewTLSConfig(t.Context(), TLSParams{KeyExchangeMode: TLSKeyExchangeStrictPQ})
	require.NoError(t, err)
	assert.Equal(t, tlsconfig.PQKeyExchangeGroups(), config.CurvePreferences)
	assert.Equal(t, uint16(tls.VersionTLS13), config.MinVersion)
	assert.False(t, allowsTLS13OrLaterAndTLS12(config), "STRICT_PQ must not enable the TLS 1.2 fallback")

	// The mode is applied after the TLS version bounds, so STRICT_PQ raises an explicit TLS 1.2 minimum.
	config, err = NewTLSConfig(t.Context(), TLSParams{MinVersion: new(uint16(tls.VersionTLS12)), KeyExchangeMode: TLSKeyExchangeStrictPQ})
	require.NoError(t, err)
	assert.Equal(t, uint16(tls.VersionTLS13), config.MinVersion)

	_, err = NewTLSConfig(t.Context(), TLSParams{MaxVersion: tls.VersionTLS12, KeyExchangeMode: TLSKeyExchangeStrictPQ})
	require.ErrorContains(t, err, "STRICT_PQ TLS key exchange mode requires TLS 1.3")

	config, err = NewTLSConfig(t.Context(), TLSParams{KeyExchangeMode: TLSKeyExchangeClassical})
	require.NoError(t, err)
	assert.Equal(t, tlsconfig.ClassicalKeyExchangeGroups(), config.CurvePreferences)
	assert.True(t, allowsTLS13OrLaterAndTLS12(config), "CLASSICAL must keep the TLS 1.2 fallback")
}
