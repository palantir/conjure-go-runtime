// Copyright (c) 2024 Palantir Technologies. All rights reserved.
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
	"context"
	"crypto/tls"
	"crypto/x509"
	"reflect"

	"github.com/palantir/pkg/refreshable/v2"
	"github.com/palantir/pkg/tlsconfig"
	werror "github.com/palantir/witchcraft-go-error"
	"github.com/palantir/witchcraft-go-logging/wlog/svclog/svc1log"
)

// TLSParams contains the parameters needed to build a *tls.Config.
// Its fields must all be compatible with reflect.DeepEqual.
type TLSParams struct {
	MinVersion            *uint16
	MaxVersion            uint16
	ServerName            string
	CABytes               [][]byte
	CertFile              string
	KeyFile               string
	InsecureSkipVerify    bool
	DynamicCertReload     bool
	DisableSystemCertPool bool
	KeyExchangeMode       string
}

// TLSConfig hides live TLS state from reflect.DeepEqual. Reusing the pointer
// preserves equality when a validated refreshable retains its last valid value.
type TLSConfig struct {
	config func() *tls.Config
}

func WrapTLSConfig(config *tls.Config) *TLSConfig {
	return &TLSConfig{config: func() *tls.Config { return config }}
}

// NewRefreshableTLSConfig evaluates the provided TLSParams and returns a RefreshableTLSConfig that will update the
// underlying *tls.Config when the TLSParams change.
// IF the initial TLSParams are invalid, NewRefreshableTLSConfig will return an error.
// If the updated TLSParams are invalid, the RefreshableTLSConfig will continue to use the previous value and log the error.
//
// N.B. This subscription only fires when the paths are updated, not when the contents of the files are updated.
// When DynamicCertReload is enabled, the cert/key files are re-read on each TLS handshake via GetClientCertificate.
func NewRefreshableTLSConfig(ctx context.Context, params refreshable.Validated[TLSParams]) (refreshable.Validated[*TLSConfig], error) {
	var previousParams TLSParams
	var previousConfig *TLSConfig
	r, err := refreshable.MapValidatedAuto(ctx, params, func(ctx context.Context, p TLSParams) (*TLSConfig, error) {
		// Validation recovery can notify again with unchanged parameters.
		if previousConfig != nil {
			if reflect.DeepEqual(previousParams, p) {
				return previousConfig, nil
			}
			svc1log.FromContext(ctx).Debug("Reconstructing TLS Config")
		}
		config, err := NewTLSConfig(ctx, p)
		if err != nil {
			return nil, err
		}
		previousParams, previousConfig = p, WrapTLSConfig(config)
		return previousConfig, nil
	})
	if err != nil {
		return nil, werror.WrapWithContextParams(ctx, err, "failed to build RefreshableTLSConfig")
	}
	return r, nil
}

// NewTLSConfig returns a *tls.Config built from the provided TLSParams.
func NewTLSConfig(ctx context.Context, p TLSParams) (*tls.Config, error) {
	var tlsParams []tlsconfig.ClientParam
	if len(p.CABytes) > 0 || p.DisableSystemCertPool {
		var certPoolOptions []tlsconfig.CertPoolOption
		for _, ca := range p.CABytes {
			if len(ca) > 0 {
				certPoolOptions = append(certPoolOptions, tlsconfig.CertPoolOptionCABytes(ca))
			}
		}
		certPool := x509.NewCertPool()
		if !p.DisableSystemCertPool {
			var err error
			certPool, err = x509.SystemCertPool()
			if err != nil {
				return nil, werror.WrapWithContextParams(ctx, err, "building system certificate pool")
			}
		}
		tlsParams = append(tlsParams, tlsconfig.ClientRootCAs(tlsconfig.AugmentCertPoolWithCertPoolOptions(certPool, certPoolOptions)))
	}
	if p.CertFile != "" && p.KeyFile != "" {
		if p.DynamicCertReload {
			tlsParams = append(tlsParams, tlsconfig.ClientKeyPair(tlsconfig.TLSCertFromFiles(p.CertFile, p.KeyFile)))
		} else {
			tlsParams = append(tlsParams, tlsconfig.ClientKeyPairFiles(p.CertFile, p.KeyFile))
		}
	}
	if p.InsecureSkipVerify {
		tlsParams = append(tlsParams, tlsconfig.ClientInsecureSkipVerify())
	}
	tlsConfig, err := tlsconfig.NewClientConfig(tlsParams...)
	if err != nil {
		return nil, werror.WrapWithContextParams(ctx, err, "failed to build tlsConfig")
	}
	if p.MinVersion != nil {
		tlsConfig.MinVersion = *p.MinVersion
	}
	tlsConfig.MaxVersion = p.MaxVersion
	tlsConfig.ServerName = p.ServerName
	if err := ApplyTLSKeyExchangeMode(tlsConfig, p.KeyExchangeMode); err != nil {
		return nil, werror.WrapWithContextParams(ctx, err, "failed to build tlsConfig")
	}
	return tlsConfig, nil
}
