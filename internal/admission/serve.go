// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"errors"
	"net/http"
	"regexp"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func configure(args []string) (handler, error) {
	account := regexp.MustCompile(`^system:serviceaccount:[a-z0-9-]+:[a-z0-9.-]+$`)
	pinned := regexp.MustCompile(`^[^@[:space:]]+@sha256:[0-9a-f]{64}$`)
	if len(args) < 3 || !account.MatchString(args[0]) || !account.MatchString(args[1]) || args[0] == args[1] {
		return handler{}, errors.New("expected distinct Coop and Job controller service accounts and pinned images")
	}
	h := handler{coop: args[0], controller: args[1]}
	h.images = make(map[string]bool)
	for _, image := range args[2:] {
		if !pinned.MatchString(image) {
			return handler{}, errors.New("pigeon image must be pinned by digest")
		}
		h.images[image] = true
	}
	return h, nil
}

// Serve runs in a separate deployment using a read-only verifier identity.
func Serve(args []string) error {
	h, err := configure(args)
	if err != nil {
		return err
	}
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return err
	}
	cfg.Timeout = 2 * time.Second
	h.client, err = kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	server := &http.Server{Addr: ":8443", Handler: h, ReadTimeout: 5 * time.Second, WriteTimeout: 8 * time.Second, IdleTimeout: 30 * time.Second}
	return server.ListenAndServeTLS("/etc/coop-admission/tls.crt", "/etc/coop-admission/tls.key")
}
