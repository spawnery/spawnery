/*
Copyright paul_wtf.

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

package controller

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/podspec"
)

// bedrockExpose is spec.bedrock.expose, nil while Bedrock is off.
func bedrockExpose(group *spawneryv1alpha1.ProxyGroup) *spawneryv1alpha1.ExposeSpec {
	if group.Spec.Bedrock == nil {
		return nil
	}
	return &group.Spec.Bedrock.Expose
}

func (r *ProxyGroupReconciler) reconcileBedrockService(
	ctx context.Context,
	group *spawneryv1alpha1.ProxyGroup,
) (*corev1.Service, error) {
	port, _ := group.BedrockPort()
	servicePort := func(name string, protocol corev1.Protocol) corev1.ServicePort {
		return corev1.ServicePort{Name: name, Port: port, TargetPort: intstr.FromString(name), Protocol: protocol}
	}
	return r.reconcileSideService(ctx, group, podspec.BedrockServiceName(group.Name), bedrockExpose(group),
		podspec.ProxyLabels(group.Spec.NetworkRef.Name, group.Name),
		servicePort(podspec.BedrockTCPPortName, corev1.ProtocolTCP),
		servicePort(podspec.BedrockUDPPortName, corev1.ProtocolUDP))
}

// bedrockAddress counts only pods that carry the Bedrock port: switching
// Bedrock on leaves the old proxies Ready, without it, until they are replaced.
func bedrockAddress(group *spawneryv1alpha1.ProxyGroup, pods []corev1.Pod, svc *corev1.Service) string {
	port, on := group.BedrockPort()
	if !on {
		return ""
	}
	var listening []corev1.Pod
	for i := range pods {
		if declaresPort(&pods[i], podspec.BedrockUDPPortName) {
			listening = append(listening, pods[i])
		}
	}
	return exposedAddress(group.Spec.Bedrock.Expose, listening, svc, podspec.BedrockUDPPortName, port)
}

func declaresPort(pod *corev1.Pod, name string) bool {
	for _, c := range pod.Spec.Containers {
		for _, p := range c.Ports {
			if p.Name == name {
				return true
			}
		}
	}
	return false
}

func setBedrockCondition(group *spawneryv1alpha1.ProxyGroup, serviceErr error) {
	cond := metav1.Condition{Type: spawneryv1alpha1.ConditionBedrock, Status: metav1.ConditionTrue,
		Reason:  spawneryv1alpha1.ReasonBedrockExposed,
		Message: "the Bedrock port is exposed; whether Geyser listens on it is not checked"}
	switch {
	case group.Spec.Bedrock == nil:
		meta.RemoveStatusCondition(&group.Status.Conditions, spawneryv1alpha1.ConditionBedrock)
		return
	case errors.Is(serviceErr, errForeignService):
		cond.Status, cond.Reason = metav1.ConditionFalse, spawneryv1alpha1.ReasonBedrockServiceNotOurs
		cond.Message = fmt.Sprintf("Service %q exists and is not controlled by this group; Bedrock players have no way in",
			podspec.BedrockServiceName(group.Name))
	case serviceErr != nil:
		cond.Status, cond.Reason = metav1.ConditionFalse, spawneryv1alpha1.ReasonBedrockServiceRejected
		cond.Message = serviceErr.Error()
	}
	meta.SetStatusCondition(&group.Status.Conditions, cond)
}
