//go:build e2e

/*
Copyright 2026.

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

package e2e

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fleetv1alpha1 "github.com/konsole-is/camunda-operator/api/fleet/v1alpha1"
	v1 "github.com/konsole-is/camunda-operator/api/v1"
)

const (
	claimName  = "orders"
	backupName = "orders-backup"
	// fixtureName names the platform config, the release, and the cluster
	// preset.
	fixtureName = "journey"
	// searchServerClass is the SearchServerClass that the operator creates
	// when it starts. It runs Elasticsearch through ECK.
	searchServerClass = "eck"

	sectionBackupStorage    = "backup-storage"
	sectionSecondaryStorage = "secondary-storage"

	registrationSearchServer = "search-server"

	outputObjectStorageConfig = "objectStorageConfig"

	claimReadyTimeout = 20 * time.Minute
	backupTimeout     = 15 * time.Minute
	deletionTimeout   = 10 * time.Minute
	podTimeout        = 2 * time.Minute
)

// requiredEnv returns the environment variable name, and fails the spec when
// it is not set.
func requiredEnv(name string) string {
	value := os.Getenv(name)
	Expect(value).NotTo(BeEmpty(), "%s is not set: test/e2e/run.sh sets it", name)

	return value
}

func createAll(objs ...client.Object) {
	for _, obj := range objs {
		Expect(k8s.Create(ctx, obj)).To(Succeed(), "creating %T %s", obj, obj.GetName())
	}
}

// basicPlatform returns a platform config with basic authentication and no
// license, so the cluster runs in non-production mode.
func basicPlatform(name string) *v1.CamundaPlatformConfig {
	return &v1.CamundaPlatformConfig{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       v1.CamundaPlatformConfigSpec{Auth: &v1.PlatformAuthSpec{Method: v1.AuthenticationMethodBasic}},
	}
}

// release returns a release of the Camunda and Elasticsearch versions that
// the operator at the api ref was tested with.
func release(name string) *v1.CamundaRelease {
	return &v1.CamundaRelease{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1.CamundaReleaseSpec{
			Version: requiredEnv("CAMUNDA_VERSION"),
			SearchServer: &v1.ReleaseSearchServerSpec{Versions: []v1.ReleaseSearchServerVersion{{
				Engine:  v1.SearchEngineElasticsearch,
				Version: requiredEnv("ELASTICSEARCH_VERSION"),
			}}},
		},
	}
}

// clusterPreset returns a cluster of one broker and one gateway that fits a
// kind node beside Elasticsearch, with the sizes of the operator's own e2e
// flows.
func clusterPreset(name string) *v1.CamundaClusterPreset {
	return &v1.CamundaClusterPreset{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1.CamundaClusterPresetSpec{Cluster: v1.CamundaClusterSpec{
			Zeebe: &v1.ZeebeSpec{
				WorkloadSpec: v1.WorkloadSpec{Resources: requests("1", "1.5Gi")},
				StorageSize:  new(resource.MustParse("1Gi")),
			},
			Gateway: &v1.GatewaySpec{WorkloadSpec: v1.WorkloadSpec{Resources: requests("500m", "512Mi")}},
		}},
	}
}

// searchServerParameters returns the fixed parameters of search-server: one
// Elasticsearch node of the class eck that fits a kind node beside the
// cluster. Elasticsearch sizes its heap from the memory limit.
func searchServerParameters() fleetv1alpha1.ParameterPolicies {
	cpu, memory, limit := resource.MustParse("500m"), resource.MustParse("1Gi"), resource.MustParse("1536Mi")

	return fleetv1alpha1.ParameterPolicies{
		"class": fixedParameter(searchServerClass),
		"size": fixedParameter(v1.ServerSize{Resources: &v1.ServerResources{
			Requests: &v1.CPUAndMemory{CPU: &cpu, Memory: &memory},
			Limits:   &v1.CPUAndMemory{Memory: &limit},
		}}),
		"instances":   fixedParameter(1),
		"storageSize": fixedParameter("1Gi"),
	}
}

func requests(cpu, memory string) *corev1.ResourceRequirements {
	return &corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(cpu),
			corev1.ResourceMemory: resource.MustParse(memory),
		},
	}
}

// environmentNamespace returns the namespace name of the Environment
// environment.
func environmentNamespace(name, environment string) *corev1.Namespace {
	return &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{fleetv1alpha1.LabelEnvironment: environment},
		},
	}
}

// onlyRegistration returns the policy of a section that requires
// registration and allows no other.
func onlyRegistration(registration string) fleetv1alpha1.SectionPolicy {
	return fleetv1alpha1.SectionPolicy{Required: true, Default: registration, Allowed: []string{registration}}
}

// fixedParameter returns the policy of a parameter whose value is value,
// which a claim cannot change.
func fixedParameter(value any) fleetv1alpha1.ParameterPolicy {
	raw, err := json.Marshal(value)
	Expect(err).NotTo(HaveOccurred())

	return fleetv1alpha1.ParameterPolicy{Value: &apiextensionsv1.JSON{Raw: raw}}
}

// keysOfBackup returns the keys that hold id as one path segment. Zeebe
// writes each partition of a backup under <partition>/<backup ID>/, so a
// backup that completed has at least one such key.
func keysOfBackup(keys []string, id int64) []string {
	segment := strconv.FormatInt(id, 10)

	return slices.DeleteFunc(slices.Clone(keys), func(key string) bool {
		return !slices.Contains(strings.Split(key, "/"), segment)
	})
}
