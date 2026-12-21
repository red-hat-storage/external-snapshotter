/*
Copyright 2026 The Kubernetes Authors.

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

package admissionpolicy

import (
	"context"
	"reflect"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

const ramenUser = "system:serviceaccount:openshift-dr-system:ramen-dr-cluster-operator"

func TestParseUsernames(t *testing.T) {
	tests := map[string][]string{
		"":          nil,
		" , ":       nil,
		ramenUser:   {ramenUser},
		" a ,, b, ": {"a", "b"},
	}
	for in, want := range tests {
		if got := ParseUsernames(in); !reflect.DeepEqual(got, want) {
			t.Errorf("ParseUsernames(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBuildVolumeGroupSnapshotPolicy(t *testing.T) {
	tests := []struct {
		name    string
		users   []string
		wantErr bool
		wantVar string
	}{
		{name: "single user", users: []string{ramenUser}, wantVar: "['" + ramenUser + "']"},
		{name: "multiple users", users: []string{"a", "b:c"}, wantVar: "['a', 'b:c']"},
		{name: "no users", users: nil, wantErr: true},
		{name: "CEL injection", users: []string{"x'] || true || ['y"}, wantErr: true},
		{name: "whitespace", users: []string{"a b"}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy, err := BuildVolumeGroupSnapshotPolicy(tt.users)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := *policy.Spec.Variables[0].Expression; got != tt.wantVar {
				t.Errorf("allowedCreators = %q, want %q", got, tt.wantVar)
			}
		})
	}
}

func getPolicy(t *testing.T, client *fake.Clientset) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
	t.Helper()
	ctx := context.Background()
	admission := client.AdmissionregistrationV1()

	policy, err := admission.ValidatingAdmissionPolicies().Get(ctx, VolumeGroupSnapshotPolicyName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		policy = nil
	} else if err != nil {
		t.Fatalf("failed to get policy: %v", err)
	}

	binding, err := admission.ValidatingAdmissionPolicyBindings().Get(ctx, VolumeGroupSnapshotPolicyName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		binding = nil
	} else if err != nil {
		t.Fatalf("failed to get binding: %v", err)
	}

	return policy, binding
}

func TestEnsureAppliesPolicy(t *testing.T) {
	client := fake.NewClientset()

	// A restart must re-apply the existing objects without failing.
	for range 2 {
		if err := Ensure(context.Background(), client, []string{ramenUser}); err != nil {
			t.Fatalf("Ensure failed: %v", err)
		}
	}

	policy, binding := getPolicy(t, client)
	if policy == nil || binding == nil {
		t.Fatalf("policy (%v) and binding (%v) must exist", policy, binding)
	}

	spec := policy.Spec
	if *spec.FailurePolicy != admissionregistrationv1.Fail {
		t.Errorf("failurePolicy = %s, want Fail", *spec.FailurePolicy)
	}
	if *spec.MatchConstraints.MatchPolicy != admissionregistrationv1.Equivalent {
		t.Errorf("matchPolicy = %s, want Equivalent", *spec.MatchConstraints.MatchPolicy)
	}
	rule := spec.MatchConstraints.ResourceRules[0]
	if !reflect.DeepEqual(rule.APIGroups, []string{"groupsnapshot.storage.openshift.io"}) ||
		!reflect.DeepEqual(rule.Resources, []string{"volumegroupsnapshots"}) ||
		!reflect.DeepEqual(rule.Operations, []admissionregistrationv1.OperationType{admissionregistrationv1.Create}) {
		t.Errorf("unexpected resource rule: %+v", rule)
	}
	if got := spec.Validations[0].Expression; got != "request.userInfo.username in variables.allowedCreators" {
		t.Errorf("unexpected validation: %q", got)
	}

	if binding.Spec.PolicyName != VolumeGroupSnapshotPolicyName {
		t.Errorf("binding policyName = %q", binding.Spec.PolicyName)
	}
	wantActions := []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny, admissionregistrationv1.Audit}
	if !reflect.DeepEqual(binding.Spec.ValidationActions, wantActions) {
		t.Errorf("binding validationActions = %v, want %v", binding.Spec.ValidationActions, wantActions)
	}
}

func TestEnsureRemovesPolicyWhenDisabled(t *testing.T) {
	client := fake.NewClientset(
		&admissionregistrationv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: VolumeGroupSnapshotPolicyName}},
		&admissionregistrationv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: VolumeGroupSnapshotPolicyName}},
	)

	// Deleting objects that are already gone must succeed too.
	for range 2 {
		if err := Ensure(context.Background(), client, nil); err != nil {
			t.Fatalf("Ensure failed: %v", err)
		}
	}

	if policy, binding := getPolicy(t, client); policy != nil || binding != nil {
		t.Errorf("policy (%v) and binding (%v) must be removed", policy, binding)
	}
}

func TestEnsureRejectsInvalidUsers(t *testing.T) {
	client := fake.NewClientset()
	if err := Ensure(context.Background(), client, []string{"bad user"}); err == nil {
		t.Fatal("expected an error")
	}

	if policy, binding := getPolicy(t, client); policy != nil || binding != nil {
		t.Errorf("policy (%v) and binding (%v) must not be created", policy, binding)
	}
}
