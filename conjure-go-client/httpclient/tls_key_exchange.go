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

package httpclient

import (
	"github.com/palantir/conjure-go-runtime/v3/conjure-go-client/httpclient/internal/refreshingclient"
)

// TLSKeyExchangeMode selects the key exchange groups that the client offers in TLS handshakes.
//
// Every mode, including the default PREFER_PQ, sets an explicit list of key exchange groups
// (tls.Config.CurvePreferences). An explicit list replaces the crypto/tls defaults, so the GODEBUG tlsmlkem and
// tlssecpmlkem settings have no effect on the key exchange groups offered by the client. To disable post-quantum key
// exchange, use TLSKeyExchangeClassical instead. A client configured with WithTLSConfig uses the key exchange groups
// of the provided config, and therefore the crypto/tls defaults and GODEBUG settings if it does not set any, unless
// WithTLSKeyExchangeMode is applied after WithTLSConfig.
type TLSKeyExchangeMode string

const (
	// TLSKeyExchangePreferPQ offers the union of tlsconfig.PQKeyExchangeGroups and
	// tlsconfig.ClassicalKeyExchangeGroups, preferring post-quantum key exchange while retaining classical fallback.
	// This is the default mode.
	TLSKeyExchangePreferPQ TLSKeyExchangeMode = refreshingclient.TLSKeyExchangePreferPQ
	// TLSKeyExchangeStrictPQ offers only post-quantum key exchange groups (tlsconfig.PQKeyExchangeGroups) and raises
	// the minimum TLS version to 1.3, which also disables the TLS 1.2 fallback. Handshakes with servers that do not
	// support any of these groups fail.
	TLSKeyExchangeStrictPQ TLSKeyExchangeMode = refreshingclient.TLSKeyExchangeStrictPQ
	// TLSKeyExchangeClassical offers only classical key exchange groups (tlsconfig.ClassicalKeyExchangeGroups). It
	// should only be used as a last resort, such as for servers or network devices that fail post-quantum handshakes.
	// It replaces GODEBUG=tlsmlkem=0 as the way to disable post-quantum key exchange for the client.
	TLSKeyExchangeClassical TLSKeyExchangeMode = refreshingclient.TLSKeyExchangeClassical
)
