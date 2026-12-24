// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestReview(t *testing.T) {
	job := pigeonJobFixture(t)
	data, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	h, err := configure([]string{"system:serviceaccount:fleet:coop", "system:serviceaccount:kube-system:job-controller", testPigeonImage})
	if err != nil {
		t.Fatal(err)
	}
	req := &admissionv1.AdmissionRequest{UID: "review-id", Name: job.Name, Namespace: job.Namespace, Operation: admissionv1.Create, Resource: metav1.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}, Kind: metav1.GroupVersionKind{Group: "batch", Version: "v1", Kind: "Job"}}
	req.UserInfo.Username = h.coop
	req.Object.Raw = data
	for name, change := range map[string]func(*admissionv1.AdmissionRequest){
		"ok":              func(*admissionv1.AdmissionRequest) {},
		"other account":   func(r *admissionv1.AdmissionRequest) { r.UserInfo.Username = h.controller },
		"other namespace": func(r *admissionv1.AdmissionRequest) { r.Namespace = "other" },
		"update":          func(r *admissionv1.AdmissionRequest) { r.Operation = admissionv1.Update },
		"subresource":     func(r *admissionv1.AdmissionRequest) { r.SubResource = "status" },
		"wrong kind":      func(r *admissionv1.AdmissionRequest) { r.Kind.Kind = "Pod" },
		"wrong name":      func(r *admissionv1.AdmissionRequest) { r.Name = "other" },
		"missing object":  func(r *admissionv1.AdmissionRequest) { r.Object.Raw = nil },
	} {
		t.Run(name, func(t *testing.T) {
			r := req.DeepCopy()
			change(r)
			review := admissionv1.AdmissionReview{TypeMeta: metav1.TypeMeta{APIVersion: "admission.k8s.io/v1", Kind: "AdmissionReview"}, Request: r}
			body, err := json.Marshal(review)
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/validate", bytes.NewReader(body)))
			var out admissionv1.AdmissionReview
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.TypeMeta != review.TypeMeta || out.Request != nil || out.Response == nil || out.Response.UID != req.UID || out.Response.Allowed != (name == "ok") {
				t.Fatal("wrong admission response")
			}
		})
	}
	for _, s := range []string{"{", "{}", "null"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/validate", bytes.NewBufferString(s)))
		if w.Code != 400 {
			t.Error("malformed input accepted")
		}
	}
}
