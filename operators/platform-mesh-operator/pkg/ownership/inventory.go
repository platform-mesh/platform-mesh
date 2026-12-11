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

package ownership

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	UIDLabel            = "core.platform-mesh.io/platformmesh-uid"
	NameAnnotation      = "core.platform-mesh.io/platformmesh-name"
	NamespaceAnnotation = "core.platform-mesh.io/platformmesh-namespace"
	inventoryKey        = "inventory.json"
)

type Entry struct {
	Parent     *Entry    `json:"parent,omitempty"`
	Target     string    `json:"target"`
	Workspace  string    `json:"workspace,omitempty"`
	APIVersion string    `json:"apiVersion"`
	Kind       string    `json:"kind"`
	Namespace  string    `json:"namespace,omitempty"`
	Name       string    `json:"name"`
	UID        types.UID `json:"uid,omitempty"`
	Phase      string    `json:"phase,omitempty"`
}

type Inventory struct {
	Entries   []Entry `json:"entries,omitempty"`
	Preserved []Entry `json:"preserved,omitempty"`
	Phase     string  `json:"phase,omitempty"`
}

func Key(pm *pmcorev1alpha1.PlatformMesh) ctrlruntimeclient.ObjectKey {
	return ctrlruntimeclient.ObjectKey{Namespace: pm.Namespace, Name: pm.Name + "-cleanup"}
}

func decode(cm *corev1.ConfigMap, pm *pmcorev1alpha1.PlatformMesh) (*Inventory, error) {
	if cm.Labels[UIDLabel] != string(pm.UID) {
		return nil, fmt.Errorf("inventory %s/%s does not belong to PlatformMesh UID %s", cm.Namespace, cm.Name, pm.UID)
	}
	inv := &Inventory{}
	if err := json.Unmarshal([]byte(cm.Data[inventoryKey]), inv); err != nil {
		return nil, fmt.Errorf("decode cleanup inventory: %w", err)
	}
	return inv, nil
}

func Load(ctx context.Context, cl ctrlruntimeclient.Client, pm *pmcorev1alpha1.PlatformMesh) (*Inventory, error) {
	cm := &corev1.ConfigMap{}
	if err := UnwrapClient(cl).Get(ctx, Key(pm), cm); err != nil {
		if apierrors.IsNotFound(err) {
			return &Inventory{}, nil
		}
		return nil, err
	}
	return decode(cm, pm)
}

func mutate(ctx context.Context, cl ctrlruntimeclient.Client, pm *pmcorev1alpha1.PlatformMesh, fn func(*Inventory) error) error {
	if pm.UID == "" {
		return fmt.Errorf("cannot record cleanup inventory without PlatformMesh UID")
	}
	cl = UnwrapClient(cl)
	return retry.OnError(retry.DefaultBackoff, func(err error) bool {
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		cm := &corev1.ConfigMap{}
		err := cl.Get(ctx, Key(pm), cm)
		creating := apierrors.IsNotFound(err)
		inv := &Inventory{}
		if creating {
			cm = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
				Name: Key(pm).Name, Namespace: pm.Namespace,
				Labels: map[string]string{UIDLabel: string(pm.UID)},
			}}
		} else if err != nil {
			return err
		} else {
			inv, err = decode(cm, pm)
			if err != nil {
				return err
			}
		}
		before, _ := json.Marshal(inv)
		refs := cm.OwnerReferences
		// The inventory must survive foreground deletion until ordered cleanup completes.
		cm.OwnerReferences = slices.DeleteFunc(slices.Clone(refs), func(ref metav1.OwnerReference) bool {
			return ref.Kind == "PlatformMesh" && ref.UID == pm.UID
		})
		removedOwner := len(refs) != len(cm.OwnerReferences)
		if err := fn(inv); err != nil {
			return err
		}
		data, err := json.Marshal(inv)
		if err != nil {
			return err
		}
		if !creating && !removedOwner && string(before) == string(data) {
			return nil
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[inventoryKey] = string(data)
		if creating {
			return cl.Create(ctx, cm)
		}
		return cl.Update(ctx, cm)
	})
}

func sameIdentity(a, b Entry) bool {
	return a.Target == b.Target && a.Workspace == b.Workspace && a.APIVersion == b.APIVersion && a.Kind == b.Kind && a.Namespace == b.Namespace && a.Name == b.Name
}

func mergeEntry(inv *Inventory, entry Entry) error {
	i := slices.IndexFunc(inv.Entries, func(existing Entry) bool { return sameIdentity(existing, entry) })
	if i < 0 {
		inv.Entries = append(inv.Entries, entry)
		return nil
	}
	old := inv.Entries[i]
	// A child rediscovered through its producer was recreated by it (for example by
	// Flux remediation); only entries without a verified producer must refuse.
	if old.UID != "" && entry.UID != "" && old.UID != entry.UID && entry.Parent == nil {
		return fmt.Errorf("cleanup target %s %s/%s changed UID", entry.Kind, entry.Namespace, entry.Name)
	}
	if entry.UID != "" {
		inv.Entries[i].UID = entry.UID
	}
	if entry.Phase != "" {
		inv.Entries[i].Phase = entry.Phase
	}
	if entry.Parent != nil {
		// A certificate dependency is more precise than the KCP label shared
		// by its generated Secret and the installation root.
		if old.Parent == nil || entry.Kind != "Secret" || old.Parent.Kind != "Certificate" || entry.Parent.Kind == "Certificate" {
			inv.Entries[i].Parent = entry.Parent
		}
	}
	return nil
}

func Record(ctx context.Context, cl ctrlruntimeclient.Client, pm *pmcorev1alpha1.PlatformMesh, entry Entry) error {
	return mutate(ctx, cl, pm, func(inv *Inventory) error { return mergeEntry(inv, entry) })
}

func beginCreation(ctx context.Context, cl ctrlruntimeclient.Client, pm *pmcorev1alpha1.PlatformMesh, entry Entry) error {
	return mutate(ctx, cl, pm, func(inv *Inventory) error {
		for i := range inv.Entries {
			if sameIdentity(inv.Entries[i], entry) {
				inv.Entries[i].UID = ""
				return nil
			}
		}
		return mergeEntry(inv, entry)
	})
}

func preserve(ctx context.Context, cl ctrlruntimeclient.Client, pm *pmcorev1alpha1.PlatformMesh, entry Entry) error {
	return mutate(ctx, cl, pm, func(inv *Inventory) error {
		if !slices.ContainsFunc(inv.Preserved, func(existing Entry) bool { return sameIdentity(existing, entry) }) {
			inv.Preserved = append(inv.Preserved, entry)
		}
		return nil
	})
}

func Remove(ctx context.Context, cl ctrlruntimeclient.Client, pm *pmcorev1alpha1.PlatformMesh, entry Entry) error {
	return mutate(ctx, cl, pm, func(inv *Inventory) error {
		inv.Entries = slices.DeleteFunc(inv.Entries, func(existing Entry) bool {
			if sameIdentity(existing, entry) {
				return true
			}
			path := entry.Workspace + ":" + entry.Name
			return entry.Target == "kcp" && entry.Kind == "Workspace" && existing.Target == "kcp" && (existing.Workspace == path || strings.HasPrefix(existing.Workspace, path+":"))
		})
		return nil
	})
}

// Save merges entries so concurrent resource reconciliations cannot lose targets.
func Save(ctx context.Context, cl ctrlruntimeclient.Client, pm *pmcorev1alpha1.PlatformMesh, inventory *Inventory) error {
	return mutate(ctx, cl, pm, func(inv *Inventory) error {
		for _, entry := range inventory.Entries {
			if err := mergeEntry(inv, entry); err != nil {
				return err
			}
		}
		if inventory.Phase != "" {
			inv.Phase = inventory.Phase
		}
		return nil
	})
}

func SetPhase(ctx context.Context, cl ctrlruntimeclient.Client, pm *pmcorev1alpha1.PlatformMesh, phase string) error {
	return mutate(ctx, cl, pm, func(inv *Inventory) error { inv.Phase = phase; return nil })
}
