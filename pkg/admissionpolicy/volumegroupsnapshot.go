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

// Package admissionpolicy manages the ValidatingAdmissionPolicy that restricts
// which users may create VolumeGroupSnapshot objects.
//
// OLM cannot install ValidatingAdmissionPolicy objects from a bundle, so the
// snapshot-controller creates the policy and its binding when it starts.
package admissionpolicy

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	admissionregistrationv1ac "k8s.io/client-go/applyconfigurations/admissionregistration/v1"
	"k8s.io/client-go/kubernetes"

	groupsnapshotv1beta1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumegroupsnapshot/v1beta1"
)

const (
	// VolumeGroupSnapshotPolicyName is the name of the
	// ValidatingAdmissionPolicy and ValidatingAdmissionPolicyBinding that
	// restrict who may create VolumeGroupSnapshot objects.
	VolumeGroupSnapshotPolicyName = "ramen-only-volumegroupsnapshot"

	fieldManager = "odf-external-snapshotter-operator"
)

// usernameRegexp limits the characters accepted in usernames. The usernames
// are embedded in CEL string literals, so quotes, backslashes and whitespace
// must never reach the policy.
var usernameRegexp = regexp.MustCompile(`^[A-Za-z0-9:._@-]+$`)

// ParseUsernames splits a comma separated list of usernames, trimming
// whitespace and dropping empty entries.
func ParseUsernames(val string) []string {
	var users []string
	for _, user := range strings.Split(val, ",") {
		if user = strings.TrimSpace(user); user != "" {
			users = append(users, user)
		}
	}

	return users
}

// BuildVolumeGroupSnapshotPolicy returns the ValidatingAdmissionPolicy that
// only allows the given users to create VolumeGroupSnapshot objects.
func BuildVolumeGroupSnapshotPolicy(allowedCreators []string) (*admissionregistrationv1ac.ValidatingAdmissionPolicyApplyConfiguration, error) {
	if len(allowedCreators) == 0 {
		return nil, fmt.Errorf("at least one allowed VolumeGroupSnapshot creator is required")
	}

	quoted := make([]string, 0, len(allowedCreators))
	for _, user := range allowedCreators {
		if !usernameRegexp.MatchString(user) {
			return nil, fmt.Errorf("invalid username %q, it must match %s", user, usernameRegexp)
		}
		quoted = append(quoted, "'"+user+"'")
	}

	return admissionregistrationv1ac.ValidatingAdmissionPolicy(VolumeGroupSnapshotPolicyName).
		WithSpec(admissionregistrationv1ac.ValidatingAdmissionPolicySpec().
			WithFailurePolicy(admissionregistrationv1.Fail).
			WithMatchConstraints(admissionregistrationv1ac.MatchResources().
				WithMatchPolicy(admissionregistrationv1.Equivalent).
				WithResourceRules(admissionregistrationv1ac.NamedRuleWithOperations().
					WithAPIGroups(groupsnapshotv1beta1.GroupName).
					WithAPIVersions("*").
					WithOperations(admissionregistrationv1.Create).
					WithResources("volumegroupsnapshots"),
				),
			).
			WithVariables(
				admissionregistrationv1ac.Variable().
					WithName("allowedCreators").
					WithExpression("[" + strings.Join(quoted, ", ") + "]"),
			).
			WithValidations(
				admissionregistrationv1ac.Validation().
					WithExpression("request.userInfo.username in variables.allowedCreators").
					WithMessage("VolumeGroupSnapshot objects may only be created by the Ramen DR cluster operator."),
			),
		), nil
}

func buildVolumeGroupSnapshotPolicyBinding() *admissionregistrationv1ac.ValidatingAdmissionPolicyBindingApplyConfiguration {
	return admissionregistrationv1ac.ValidatingAdmissionPolicyBinding(VolumeGroupSnapshotPolicyName).
		WithSpec(admissionregistrationv1ac.ValidatingAdmissionPolicyBindingSpec().
			WithPolicyName(VolumeGroupSnapshotPolicyName).
			WithValidationActions(admissionregistrationv1.Deny, admissionregistrationv1.Audit),
		)
}

// Ensure creates or updates the VolumeGroupSnapshot ValidatingAdmissionPolicy
// and its binding so that only allowedCreators may create VolumeGroupSnapshot
// objects. When allowedCreators is empty, the policy and binding are removed.
//
// This runs once at startup, it does not watch for later changes to the
// objects.
func Ensure(ctx context.Context, client kubernetes.Interface, allowedCreators []string) error {
	admission := client.AdmissionregistrationV1()

	if len(allowedCreators) == 0 {
		// The binding is removed first, so the policy is never left half-enforced.
		err := admission.ValidatingAdmissionPolicyBindings().Delete(ctx, VolumeGroupSnapshotPolicyName, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("failed to delete ValidatingAdmissionPolicyBinding %q: %w", VolumeGroupSnapshotPolicyName, err)
		}

		err = admission.ValidatingAdmissionPolicies().Delete(ctx, VolumeGroupSnapshotPolicyName, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("failed to delete ValidatingAdmissionPolicy %q: %w", VolumeGroupSnapshotPolicyName, err)
		}

		return nil
	}

	policy, err := BuildVolumeGroupSnapshotPolicy(allowedCreators)
	if err != nil {
		return err
	}

	opts := metav1.ApplyOptions{FieldManager: fieldManager, Force: true}

	// The policy is applied before the binding, a binding that refers to a
	// missing policy is ignored by the API server.
	if _, err := admission.ValidatingAdmissionPolicies().Apply(ctx, policy, opts); err != nil {
		return fmt.Errorf("failed to apply ValidatingAdmissionPolicy %q: %w", VolumeGroupSnapshotPolicyName, err)
	}

	if _, err := admission.ValidatingAdmissionPolicyBindings().Apply(ctx, buildVolumeGroupSnapshotPolicyBinding(), opts); err != nil {
		return fmt.Errorf("failed to apply ValidatingAdmissionPolicyBinding %q: %w", VolumeGroupSnapshotPolicyName, err)
	}

	return nil
}
