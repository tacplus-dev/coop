// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	admissionv1 "k8s.io/api/admission/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type handler struct {
	verifier
	coop, controller string
}

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/validate" {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	var review admissionv1.AdmissionReview
	if err != nil || json.Unmarshal(body, &review) != nil || review.APIVersion != "admission.k8s.io/v1" ||
		review.Kind != "AdmissionReview" || review.Request == nil || review.Request.UID == "" {
		http.Error(w, "invalid admission review", http.StatusBadRequest)
		return
	}
	req := review.Request
	response := &admissionv1.AdmissionResponse{UID: req.UID, Allowed: h.allow(r.Context(), req)}
	if !response.Allowed {
		response.Result = &metav1.Status{Message: "pigeon ownership or workload could not be verified", Code: http.StatusForbidden}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(admissionv1.AdmissionReview{TypeMeta: review.TypeMeta, Response: response})
}

// The pipeline restricts the webhook to tenant namespaces and reserved
// resources. Only the Job controller may submit the resulting Pod.
func (h handler) allow(ctx context.Context, r *admissionv1.AdmissionRequest) bool {
	if r.Operation != admissionv1.Create || r.SubResource != "" || r.Namespace == "" || r.UserInfo.Username == "" ||
		r.Resource.Version != "v1" || r.Kind.Version != "v1" || r.Kind.Group != r.Resource.Group {
		return false
	}
	decode := func(obj metav1.Object) bool {
		return json.Unmarshal(r.Object.Raw, obj) == nil && obj.GetNamespace() == r.Namespace && (r.Name == "" || obj.GetName() == r.Name)
	}
	switch r.Resource {
	case metav1.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}:
		var j batchv1.Job
		return r.Kind.Kind == "Job" && r.UserInfo.Username == h.coop && decode(&j) && validJob(&j, h.images)
	case metav1.GroupVersionResource{Version: "v1", Resource: "secrets"}:
		var s corev1.Secret
		return r.Kind.Kind == "Secret" && r.UserInfo.Username == h.coop && decode(&s) && h.allowSecret(ctx, &s)
	case metav1.GroupVersionResource{Version: "v1", Resource: "pods"}:
		var p corev1.Pod
		return r.Kind.Kind == "Pod" && r.UserInfo.Username == h.controller && decode(&p) && h.allowPod(ctx, &p)
	default:
		return false
	}
}
