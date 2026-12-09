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
	"crypto/tls"
	"strings"
)

// The values returned by KeyExchangeName.
const (
	keyExchangeNameSecP256r1          = "secp256r1"
	keyExchangeNameSecP384r1          = "secp384r1"
	keyExchangeNameSecP521r1          = "secp521r1"
	keyExchangeNameX25519             = "x25519"
	keyExchangeNameX25519MLKEM768     = "X25519MLKEM768"
	keyExchangeNameSecP256r1MLKEM768  = "SecP256r1MLKEM768"
	keyExchangeNameSecP384r1MLKEM1024 = "SecP384r1MLKEM1024"
	keyExchangeNameMLKEM1024          = "MLKEM1024"
	keyExchangeNameRSA                = "rsa"
	keyExchangeNameNone               = "none"
	keyExchangeNameUnknown            = "unknown"
)

// KeyExchangeName returns the name of the key exchange mechanism negotiated for the connection, using the IANA TLS
// Supported Groups name (for example, "X25519MLKEM768" or "secp256r1"). It returns "rsa" for TLS 1.2 RSA key exchange,
// "none" for resumed TLS 1.2 connections, which do not perform a key exchange, and "unknown" otherwise. The set of
// returned values is fixed, so it is suitable for use as a metric tag value.
func KeyExchangeName(state tls.ConnectionState) string {
	// crypto/tls reports the CurveID of the original handshake for resumed TLS 1.2 connections. Resumed TLS 1.3
	// connections perform a new key exchange, so their CurveID is reported.
	if state.DidResume && state.Version <= tls.VersionTLS12 {
		return keyExchangeNameNone
	}
	switch state.CurveID {
	case tls.CurveP256:
		return keyExchangeNameSecP256r1
	case tls.CurveP384:
		return keyExchangeNameSecP384r1
	case tls.CurveP521:
		return keyExchangeNameSecP521r1
	case tls.X25519:
		return keyExchangeNameX25519
	case tls.X25519MLKEM768:
		return keyExchangeNameX25519MLKEM768
	case tls.SecP256r1MLKEM768:
		return keyExchangeNameSecP256r1MLKEM768
	case tls.SecP384r1MLKEM1024:
		return keyExchangeNameSecP384r1MLKEM1024
	case tls.MLKEM1024:
		return keyExchangeNameMLKEM1024
	case 0:
		// RSA key exchange is the only key exchange for which crypto/tls does not report a CurveID. The prefix excludes
		// TLS_ECDHE_RSA_* cipher suites, which use ECDHE key exchange with RSA signatures.
		if state.Version != 0 && state.Version <= tls.VersionTLS12 && strings.HasPrefix(tls.CipherSuiteName(state.CipherSuite), "TLS_RSA_") {
			return keyExchangeNameRSA
		}
	}
	return keyExchangeNameUnknown
}
