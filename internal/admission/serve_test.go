// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"strings"
	"testing"
)

func TestVerifierConfig(t *testing.T) {
	coop := "system:serviceaccount:fleet:coop"
	controller := "system:serviceaccount:kube-system:job-controller"
	image := "registry.invalid/pigeon@sha256:" + strings.Repeat("a", 64)
	for _, args := range [][]string{nil, {coop, controller}, {coop, coop, image}, {"", controller, image}, {coop, controller, "pigeon:latest"}, {coop, controller, image + "x"}} {
		if _, err := configure(args); err == nil {
			t.Fatal("invalid admission configuration accepted")
		}
	}
	h, err := configure([]string{coop, controller, image})
	if err != nil || !h.images[image] || h.coop != coop || h.controller != controller {
		t.Fatal("valid configuration rejected")
	}
}
