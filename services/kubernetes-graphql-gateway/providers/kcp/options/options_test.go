/*
Copyright The Platform Mesh Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package options

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/client-go/rest"
)

func TestApplyLogicalClusterToConfig(t *testing.T) {
	tests := []struct {
		name           string
		host           string
		logicalCluster string
		wantHost       string
		wantErr        bool
	}{
		{
			name:           "empty logical cluster returns cfg unchanged",
			host:           "https://kcp.example.com/clusters/root",
			logicalCluster: "",
			wantHost:       "https://kcp.example.com/clusters/root",
		},
		{
			name:           "rewrites host path to logical cluster",
			host:           "https://kcp.example.com/clusters/root",
			logicalCluster: "root:providers",
			wantHost:       "https://kcp.example.com/clusters/root:providers",
		},
		{
			name:           "rewrites host with no path",
			host:           "https://kcp.example.com",
			logicalCluster: "root:providers",
			wantHost:       "https://kcp.example.com/clusters/root:providers",
		},
		{
			name:           "invalid host url returns error",
			host:           "://bad",
			logicalCluster: "root:providers",
			wantErr:        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &CompletedOptions{
				completedOptions: &completedOptions{
					ExtraOptions: ExtraOptions{
						APIExportEndpointSliceLogicalCluster: tt.logicalCluster,
					},
				},
			}

			cfg := &rest.Config{Host: tt.host}
			got, err := opts.ApplyLogicalClusterToConfig(cfg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got.Host != tt.wantHost {
				t.Errorf("Host = %q, want %q", got.Host, tt.wantHost)
			}

			if tt.logicalCluster != "" && got == cfg {
				t.Errorf("expected copy of rest.Config, got same pointer")
			}
			if tt.logicalCluster == "" && got != cfg {
				t.Errorf("expected unchanged rest.Config to be returned as-is")
			}
		})
	}
}

func TestClusterMetadataOverrideTLS(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caFile, []byte("kcp-ca"), 0o600); err != nil {
		t.Fatal(err)
	}

	fromKubeconfig := &CompletedOptions{completedOptions: &completedOptions{ExtraOptions: ExtraOptions{
		WorkspaceSchemaKubeconfigRestConfig: &rest.Config{
			Host:            "https://kcp.example:6443/clusters/root",
			BearerToken:     "t",
			TLSClientConfig: rest.TLSClientConfig{CAFile: caFile},
		},
	}}}
	md, err := fromKubeconfig.GetClusterMetadataOverrideFunc()("root:org")
	if err != nil {
		t.Fatal(err)
	}
	if md.Host != "https://kcp.example:6443/clusters/root:org" {
		t.Errorf("Host = %q", md.Host)
	}
	if md.CA == nil || md.CA.Data != base64.StdEncoding.EncodeToString([]byte("kcp-ca")) {
		t.Errorf("CA = %+v, want the inlined CA file", md.CA)
	}
	if md.InsecureSkipTLSVerify == nil || *md.InsecureSkipTLSVerify {
		t.Errorf("InsecureSkipTLSVerify = %v, want explicit false", md.InsecureSkipTLSVerify)
	}

	hostOnly := &CompletedOptions{completedOptions: &completedOptions{ExtraOptions: ExtraOptions{
		WorkspaceSchemaHostOverride: "https://override.example",
	}}}
	md, err = hostOnly.GetClusterMetadataOverrideFunc()("root:org")
	if err != nil {
		t.Fatal(err)
	}
	if md.Host != "https://override.example" || md.CA != nil {
		t.Errorf("metadata = %+v, want host override without CA", md)
	}
	if md.InsecureSkipTLSVerify == nil || *md.InsecureSkipTLSVerify {
		t.Errorf("InsecureSkipTLSVerify = %v, want explicit false", md.InsecureSkipTLSVerify)
	}

	// With the listener's kcp config for the same server, its CA is passed on.
	withListenerCA := &CompletedOptions{completedOptions: &completedOptions{ExtraOptions: ExtraOptions{
		WorkspaceSchemaHostOverride: "https://override.example/clusters/root",
		ListenerRestConfig:          &rest.Config{Host: "https://override.example", TLSClientConfig: rest.TLSClientConfig{CAFile: caFile}},
	}}}
	md, err = withListenerCA.GetClusterMetadataOverrideFunc()("root:org")
	if err != nil {
		t.Fatal(err)
	}
	if md.CA == nil || md.CA.Data != base64.StdEncoding.EncodeToString([]byte("kcp-ca")) {
		t.Errorf("CA = %+v, want the listener's kcp CA", md.CA)
	}
}
