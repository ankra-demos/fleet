package hardwaretelemetry_test

import (
	"bytes"
	"os"
	"reflect"
	"regexp"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"sigs.k8s.io/yaml"
)

func TestNetworkPolicyPreservesOtherConsumers(t *testing.T) {
	body, err := os.ReadFile("staging/networkpolicy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	documents := bytes.Split(body, []byte("\n---\n"))
	if len(documents) != 2 {
		t.Fatal("expected dedicated collector policy and additive gateway ingress")
	}
	policies := make([]networkingv1.NetworkPolicy, 2)
	for index, document := range documents {
		if err := yaml.UnmarshalStrict(document, &policies[index]); err != nil {
			t.Fatal(err)
		}
	}
	collector, gateway := policies[0], policies[1]
	if len(collector.Spec.Ingress) != 1 || len(collector.Spec.Ingress[0].From) != 1 {
		t.Fatal("collector must admit only the operator scraper")
	}
	peer := collector.Spec.Ingress[0].From[0]
	if peer.NamespaceSelector == nil || peer.PodSelector == nil || peer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "telemetry-system" || peer.PodSelector.MatchLabels["app.kubernetes.io/instance"] != "gke-remote-write" {
		t.Fatal("namespace and pod selectors must be combined, not alternatives")
	}
	if collector.Spec.Ingress[0].Ports[0].Port.IntVal != 9348 || len(collector.Spec.Egress) != 2 {
		t.Fatal("collector needs only scrape ingress and gateway/DNS egress")
	}
	if gateway.Name == "fleet-bmc-gateway-ingress" || !reflect.DeepEqual(gateway.Spec.PolicyTypes, []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}) || len(gateway.Spec.Egress) != 0 {
		t.Fatal("must not replace existing gateway ingress or constrain its egress")
	}
	if gateway.Spec.Ingress[0].From[0].PodSelector.MatchLabels["app.kubernetes.io/name"] != "fleet-hardware-telemetry" || gateway.Spec.Ingress[0].From[0].NamespaceSelector != nil {
		t.Fatal("gateway must admit only the same-namespace collector")
	}
	for _, ports := range [][]networkingv1.NetworkPolicyPort{gateway.Spec.Ingress[0].Ports, collector.Spec.Egress[0].Ports} {
		if len(ports) != 3 {
			t.Fatal("only the three observed gateway forwards are allowed")
		}
		for index, port := range ports {
			if port.Port == nil || port.Port.IntVal != int32(10077+index) || port.Protocol == nil || *port.Protocol != corev1.ProtocolTCP {
				t.Fatal("unexpected gateway port")
			}
		}
	}
}

func readManifest(t *testing.T, path string, destination any) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.UnmarshalStrict(body, destination); err != nil {
		t.Fatal(err)
	}
}

func TestDisabledStagingDeployment(t *testing.T) {
	var deployment appsv1.Deployment
	readManifest(t, "staging/deployment.yaml", &deployment)
	if deployment.Spec.Replicas == nil || *deployment.Spec.Replicas != 0 || deployment.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType {
		t.Fatal("template must be disabled and prevent overlapping credential holders")
	}
	pod := deployment.Spec.Template.Spec
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken || len(pod.Containers) != 1 {
		t.Fatal("collector must not gain API credentials or share a gateway pod")
	}
	container := pod.Containers[0]
	if container.Image != "invalid.example/fleet-hardware-telemetry:UNSET" {
		t.Fatal("template must require a reviewed environment image override")
	}
	if !reflect.DeepEqual(container.Args, []string{"--config=/run/telemetry/config.json", "--listen=0.0.0.0:9348", "--timeout=45s"}) {
		t.Fatal("collector flags do not match the tested contract")
	}
	if len(pod.Volumes) != 1 || pod.Volumes[0].Secret == nil || pod.Volumes[0].Secret.SecretName != "fleet-hardware-telemetry-config" || *pod.Volumes[0].Secret.DefaultMode != 0440 {
		t.Fatal("only a separately provisioned restricted telemetry Secret is allowed")
	}
	if container.SecurityContext == nil || !*container.SecurityContext.ReadOnlyRootFilesystem || *container.SecurityContext.AllowPrivilegeEscalation {
		t.Fatal("collector must run without writable root filesystem or privilege escalation")
	}
	var service corev1.Service
	readManifest(t, "staging/service.yaml", &service)
	if !reflect.DeepEqual(service.Spec.Selector, deployment.Spec.Selector.MatchLabels) || service.Spec.Ports[0].Port != 9348 {
		t.Fatal("service must expose only the dedicated collector")
	}
}

func TestScrapingRequiresSeparateOptIn(t *testing.T) {
	var kustomization struct {
		APIVersion string   `json:"apiVersion"`
		Kind       string   `json:"kind"`
		Namespace  string   `json:"namespace"`
		Resources  []string `json:"resources"`
	}
	readManifest(t, "staging/kustomization.yaml", &kustomization)
	if kustomization.Namespace != "fleet-bmc-gateway" || !reflect.DeepEqual(kustomization.Resources, []string{"deployment.yaml", "service.yaml", "networkpolicy.yaml"}) {
		t.Fatal("disabled root must not install credentials, scrapes, or change shared resources")
	}
	var scrape struct {
		APIVersion string         `json:"apiVersion"`
		Kind       string         `json:"kind"`
		Metadata   map[string]any `json:"metadata"`
		Spec       struct {
			JobName   string `json:"jobName"`
			Endpoints []struct {
				Targets       []string            `json:"targets"`
				Path          string              `json:"path"`
				Params        map[string][]string `json:"params"`
				Interval      string              `json:"interval"`
				Timeout       string              `json:"scrapeTimeout"`
				HonorLabels   bool                `json:"honorLabels"`
				Labels        map[string]string   `json:"labels"`
				MetricRelabel []struct {
					Action string   `json:"action"`
					Source []string `json:"sourceLabels"`
					Regex  string   `json:"regex"`
				} `json:"metricRelabelConfigs"`
			} `json:"targetEndpoints"`
		} `json:"spec"`
	}
	readManifest(t, "operator-scrape.yaml.example", &scrape)
	endpoint := scrape.Spec.Endpoints[0]
	if endpoint.Path != "/scrape" || endpoint.Interval != "60s" || endpoint.Timeout != "55s" || endpoint.HonorLabels || len(endpoint.Params) != 1 || len(endpoint.Params["target"]) != 1 {
		t.Fatal("scrape must use exact opaque selection and bounded timeouts")
	}
	if len(endpoint.Labels) != 2 || endpoint.Labels["device_uid"] == "" || endpoint.Labels["site"] == "" {
		t.Fatal("only trusted physical labels belong in the operator template")
	}
	if _, exists := scrape.Metadata["labels"]; exists {
		t.Fatal("operator scrape must not opt into the tenant resource collector")
	}
	rule := endpoint.MetricRelabel[0]
	if rule.Action != "keep" || !reflect.DeepEqual(rule.Source, []string{"__name__"}) {
		t.Fatal("scrape must retain only qualified metric names")
	}
	allowed := regexp.MustCompile("^(?:" + rule.Regex + ")$")
	for _, name := range []string{"idrac_sensors_fan_speed", "idrac_sensors_temperature", "idrac_system_health", "fleet_hardware_collection_success"} {
		if !allowed.MatchString(name) {
			t.Errorf("qualified family excluded: %s", name)
		}
	}
	for _, name := range []string{"idrac_power_supply_health", "idrac_system_power_on", "idrac_system_bios_info", "idrac_system_health_extra"} {
		if allowed.MatchString(name) {
			t.Errorf("unqualified family admitted: %s", name)
		}
	}
}
