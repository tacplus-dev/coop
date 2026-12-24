// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
)

func TestLiveOwnership(t *testing.T) {
	j := pigeonJobFixture(t)
	j.UID = "current"
	owner := metav1.OwnerReference{APIVersion: "batch/v1", Kind: "Job", Name: j.Name, UID: j.UID, Controller: ptr.To(true)}
	pod := &corev1.Pod{ObjectMeta: *j.Spec.Template.ObjectMeta.DeepCopy(), Spec: *j.Spec.Template.Spec.DeepCopy()}
	pod.Namespace = j.Namespace
	pod.OwnerReferences = []metav1.OwnerReference{owner}
	pod.Spec.ServiceAccountName = "default"
	pod.Spec.DeprecatedServiceAccount = "default"
	secret := &corev1.Secret{ObjectMeta: *j.ObjectMeta.DeepCopy(), Immutable: ptr.To(true), Type: corev1.SecretTypeOpaque, Data: map[string][]byte{"bootstrap.yaml": {1}, "bootstrap.token": {2}}}
	secret.OwnerReferences = []metav1.OwnerReference{owner}
	secret.UID = ""
	m := metav1.PartialObjectMetadata{TypeMeta: metav1.TypeMeta{APIVersion: "meta.k8s.io/v1", Kind: "PartialObjectMetadata"}, ObjectMeta: *secret.ObjectMeta.DeepCopy()}
	m.UID = "secret"
	for _, tc := range []struct {
		name            string
		secretOK, podOK bool
	}{
		{"matching", true, true}, {"missing secret", true, false}, {"lookup failed", false, false}, {"old secret", true, false}, {"old pod", true, false}, {"old job", false, false}, {"additional input", true, false}, {"full response", true, false}, {"terminating secret", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pod.DeepCopy()
			meta := m.DeepCopy()
			job := j.DeepCopy()
			switch tc.name {
			case "old secret":
				meta.OwnerReferences[0].UID = "former"
			case "old pod":
				p.OwnerReferences[0].UID = "former"
			case "old job":
				job.UID = "new"
			case "additional input":
				p.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "other"}}
			case "full response":
				meta.Kind = "Secret"
			case "terminating secret":
				now := metav1.Now()
				meta.DeletionTimestamp = &now
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("unexpected write")
					w.WriteHeader(403)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/apis/batch/v1/namespaces/birds/jobs/" + j.Name:
					if tc.name == "lookup failed" {
						w.WriteHeader(403)
						return
					}
					json.NewEncoder(w).Encode(job)
				case "/api/v1/namespaces/birds/secrets/" + j.Name:
					if r.Header.Get("Accept") != "application/json;as=PartialObjectMetadata;g=meta.k8s.io;v=v1" {
						t.Error("expected only metadata")
					}
					if tc.name == "missing secret" {
						w.WriteHeader(404)
						return
					}
					json.NewEncoder(w).Encode(meta)
				default:
					t.Error("unexpected lookup")
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			v := verifier{client: client, images: map[string]bool{testPigeonImage: true}}
			if v.allowSecret(t.Context(), secret) != tc.secretOK {
				t.Error("wrong Secret decision")
			}
			if v.allowPod(t.Context(), p) != tc.podOK {
				t.Error("wrong Pod decision")
			}
		})
	}
}
