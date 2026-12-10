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

	"github.com/palantir/pkg/tlsconfig"
	werror "github.com/palantir/witchcraft-go-error"
)

// TLS key exchange modes. These must match the values of httpclient.TLSKeyExchangeMode.
const (
	TLSKeyExchangePreferPQ  = "PREFER_PQ"
	TLSKeyExchangeStrictPQ  = "STRICT_PQ"
	TLSKeyExchangeClassical = "CLASSICAL"
)

// ValidateTLSKeyExchangeMode returns an error if mode is not empty or a known TLS key exchange mode.
func ValidateTLSKeyExchangeMode(mode string) error {
	switch mode {
	case "", TLSKeyExchangePreferPQ, TLSKeyExchangeStrictPQ, TLSKeyExchangeClassical:
		return nil
	}
	return werror.Error("unknown TLS key exchange mode: valid modes are PREFER_PQ, STRICT_PQ, and CLASSICAL",
		werror.UnsafeParam("tlsKeyExchange", mode))
}

// ApplyTLSKeyExchangeMode configures the key exchange groups of config for mode. An empty mode is equivalent to
// PREFER_PQ, which uses the union of tlsconfig.PQKeyExchangeGroups and tlsconfig.ClassicalKeyExchangeGroups.
// STRICT_PQ raises the minimum TLS version to 1.3 because post-quantum key exchange is only defined for TLS 1.3, so
// it must be applied after the TLS version bounds are set.
func ApplyTLSKeyExchangeMode(config *tls.Config, mode string) error {
	if err := ValidateTLSKeyExchangeMode(mode); err != nil {
		return err
	}
	switch mode {
	case "", TLSKeyExchangePreferPQ:
		config.CurvePreferences = append(tlsconfig.PQKeyExchangeGroups(), tlsconfig.ClassicalKeyExchangeGroups()...)
	case TLSKeyExchangeStrictPQ:
		if config.MaxVersion != 0 && config.MaxVersion < tls.VersionTLS13 {
			return werror.Error("STRICT_PQ TLS key exchange mode requires TLS 1.3, but the maximum TLS version is lower",
				werror.SafeParam("tlsMaxVersion", tls.VersionName(config.MaxVersion)))
		}
		// Requiring TLS 1.3 also disables the TLS 1.2 fallback, which could only use classical key exchange.
		config.MinVersion = max(config.MinVersion, tls.VersionTLS13)
		config.CurvePreferences = tlsconfig.PQKeyExchangeGroups()
	case TLSKeyExchangeClassical:
		config.CurvePreferences = tlsconfig.ClassicalKeyExchangeGroups()
	}
	return nil
}
