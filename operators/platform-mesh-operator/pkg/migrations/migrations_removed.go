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

package migrations

import (
	"context"

	kcpmanifests "go.platform-mesh.io/apis/static-assets/kcp"
	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
	gcerrors "go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// removeDropped deletes what earlier releases applied and the tree no
// longer holds: kcpmanifests.Removed and the superseded APIResourceSchemas.
//
// It must stay the last step: a step before it may still need an object a
// release dropped, for example a legacy binding it moves over. Unlike the
// other steps it is never taken out, because kcpmanifests.Removed only
// grows.
type removeDropped struct{}

func (removeDropped) Name() string { return "remove-dropped" }

func (m removeDropped) Run(ctx context.Context, deps Deps) error {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("migration", m.Name())
	opts := pmbootstrap.ApplyOptions{
		ClientFor: func(wsPath string) (ctrlruntimeclient.Client, error) {
			return deps.KcpHelper.NewKcpClient(deps.Config, wsPath)
		},
		Log: log.Logr(),
	}
	if err := pmbootstrap.Remove(ctx, kcpmanifests.Removed, opts); err != nil {
		return gcerrors.Wrap(err, "Failed to remove objects the manifests no longer hold")
	}
	if err := pmbootstrap.RemoveSupersededSchemas(ctx, kcpmanifests.SupersededSchemas, opts); err != nil {
		return gcerrors.Wrap(err, "Failed to remove superseded APIResourceSchemas")
	}
	return nil
}
