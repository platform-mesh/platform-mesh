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

package config

import (
	"time"

	"github.com/spf13/pflag"
)

type OperatorConfig struct {
	// Namespace is the namespace with kcp, the etcd clusters and the Backup objects.
	Namespace string
	// BackupTimeout is the timeout of a Backup without spec.timeout.
	BackupTimeout time.Duration
}

func NewOperatorConfig() OperatorConfig {
	return OperatorConfig{Namespace: "platform-mesh-system", BackupTimeout: time.Hour}
}

func (c *OperatorConfig) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&c.Namespace, "namespace", c.Namespace, "Namespace with kcp, the etcd clusters and the Backup objects")
	fs.DurationVar(&c.BackupTimeout, "backup-timeout", c.BackupTimeout, "A Backup without spec.timeout fails when it is not finished after this time, 0 means no timeout")
}
