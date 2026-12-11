// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
// SPDX-License-Identifier: Apache-2.0

package operator

import (
	"testing"

	"k8s.io/apimachinery/pkg/labels"

	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/api/v1alpha1"
	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/pkg/crdmeta"
)

func TestManagerCacheOptionsFiltersLibvirtDomainsByHost(t *testing.T) {
	const hostname = "test-host"

	opts := managerCacheOptions(hostname)
	if len(opts.ByObject) != 1 {
		t.Fatalf("ByObject entries = %d, want 1", len(opts.ByObject))
	}

	var selector labels.Selector
	found := false
	for obj, byObject := range opts.ByObject {
		if _, ok := obj.(*v1alpha1.LibvirtDomain); !ok {
			t.Fatalf("ByObject key = %T, want *v1alpha1.LibvirtDomain", obj)
		}
		selector = byObject.Label
		found = true
	}
	if !found || selector == nil {
		t.Fatal("LibvirtDomain label selector not configured")
	}

	if !selector.Matches(labels.Set{crdmeta.LabelHost(): hostname}) {
		t.Fatalf("selector %q does not match own host", selector.String())
	}
	if selector.Matches(labels.Set{crdmeta.LabelHost(): "other-node"}) {
		t.Fatalf("selector %q unexpectedly matches other host", selector.String())
	}
}

func TestManagerClientOptionsReadLibvirtDomainsDirectly(t *testing.T) {
	opts := managerClientOptions()
	if opts.Cache == nil {
		t.Fatal("CacheOptions missing")
	}
	if len(opts.Cache.DisableFor) != 1 {
		t.Fatalf("DisableFor entries = %d, want 1", len(opts.Cache.DisableFor))
	}
	if _, ok := opts.Cache.DisableFor[0].(*v1alpha1.LibvirtDomain); !ok {
		t.Fatalf("DisableFor[0] = %T, want *v1alpha1.LibvirtDomain", opts.Cache.DisableFor[0])
	}
}
