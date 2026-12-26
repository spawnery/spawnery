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
	"testing"

	corev1 "k8s.io/api/core/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/podspec"
)

func TestBedrockAddress(t *testing.T) {
	nodePort := spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeNodePort,
		NodePort: &spawneryv1alpha1.NodePortSpec{Port: 30132}}
	hostPort := spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeHostPort,
		HostPort: &spawneryv1alpha1.HostPortSpec{Port: 19133}}
	clusterIP := spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeClusterIP,
		ClusterIP: &spawneryv1alpha1.ClusterIPSpec{Address: "bedrock.example.net"}}
	lb := spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeLoadBalancer}

	bedrock := func(spec spawneryv1alpha1.ExposeSpec) *spawneryv1alpha1.ProxyGroup {
		g := groupExposing(lb)
		g.Spec.Bedrock = &spawneryv1alpha1.ProxyBedrockSpec{Expose: spec}
		return g
	}
	listening := func(hostIP string, hostPort int32) corev1.Pod {
		pod := readyProxyPod(hostIP, 0)
		pod.Spec.Containers[0].Ports = append(pod.Spec.Containers[0].Ports, corev1.ContainerPort{
			Name: podspec.BedrockUDPPortName, ContainerPort: 19132, HostPort: hostPort, Protocol: corev1.ProtocolUDP})
		return pod
	}
	bedrockNodePorts := &corev1.Service{Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{
		{Name: podspec.BedrockTCPPortName, NodePort: 30132},
		{Name: podspec.BedrockUDPPortName, NodePort: 30132},
	}}}
	old := readyProxyPod("192.168.1.9", 0)

	cases := []struct {
		name string
		g    *spawneryv1alpha1.ProxyGroup
		pods []corev1.Pod
		svc  *corev1.Service
		want string
	}{
		{"off", groupExposing(lb), []corev1.Pod{listening("192.168.1.10", 0)}, nil, ""},
		{"NodePort", bedrock(nodePort), []corev1.Pod{listening("192.168.1.10", 0)}, bedrockNodePorts, "192.168.1.10:30132"},
		{"a proxy from before Bedrock is passed over", bedrock(nodePort),
			[]corev1.Pod{old, listening("192.168.1.10", 0)}, bedrockNodePorts, "192.168.1.10:30132"},
		{"only proxies from before Bedrock", bedrock(nodePort), []corev1.Pod{old}, bedrockNodePorts, ""},
		{"NodePort whose Service was refused", bedrock(nodePort), []corev1.Pod{listening("192.168.1.10", 0)}, nil, ""},
		{"HostPort", bedrock(hostPort), []corev1.Pod{listening("192.168.1.10", 19133)}, nil, "192.168.1.10:19133"},
		{"LoadBalancer", bedrock(lb), []corev1.Pod{listening("192.168.1.10", 0)},
			loadBalancerService("198.51.100.4", ""), "198.51.100.4:19132"},
		{"LoadBalancer without ingress", bedrock(lb), []corev1.Pod{listening("192.168.1.10", 0)},
			loadBalancerService("", ""), ""},
		{"ClusterIP echoes the spec", bedrock(clusterIP), []corev1.Pod{listening("192.168.1.10", 0)},
			clusterIPService(), "bedrock.example.net"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := bedrockAddress(c.g, c.pods, c.svc); got != c.want {
				t.Fatalf("bedrockAddress() = %q; want %q", got, c.want)
			}
		})
	}
}
