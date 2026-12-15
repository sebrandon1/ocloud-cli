package ocloud

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// DevDeployStatusInfo is what the hub is running: the installed CSV, whether
// it is a dev build, and the identity of that build.
type DevDeployStatusInfo struct {
	CSV           string   `json:"csv" yaml:"csv"`
	Namespace     string   `json:"namespace" yaml:"namespace"`
	Dev           bool     `json:"dev" yaml:"dev"`
	Image         string   `json:"image,omitempty" yaml:"image,omitempty"`
	Digest        string   `json:"digest,omitempty" yaml:"digest,omitempty"`
	RunningDigest string   `json:"runningDigest,omitempty" yaml:"runningDigest,omitempty"`
	Branch        string   `json:"branch,omitempty" yaml:"branch,omitempty"`
	Commit        string   `json:"commit,omitempty" yaml:"commit,omitempty"`
	DeployedAt    string   `json:"deployedAt,omitempty" yaml:"deployedAt,omitempty"`
	BackupDir     string   `json:"backupDir" yaml:"backupDir"`
	BackupFound   bool     `json:"backupFound" yaml:"backupFound"`
	PodsReady     int      `json:"podsReady" yaml:"podsReady"`
	PodsTotal     int      `json:"podsTotal" yaml:"podsTotal"`
	Warnings      []string `json:"warnings,omitempty" yaml:"warnings,omitempty"`
}

// DevDeployStatus reports which build the hub runs and whether a rollback is
// possible. It reads only.
func DevDeployStatus(ctx context.Context, c *kube.Clients, namespace, backupDir string) (*DevDeployStatusInfo, error) {
	csv, err := findHubCSV(ctx, c, namespace)
	if err != nil {
		return nil, err
	}
	namespace = csv.GetNamespace()
	annotations := csv.GetAnnotations()
	info := &DevDeployStatusInfo{
		CSV:        csv.GetName(),
		Namespace:  namespace,
		Image:      annotations[DevDeployImageAnnotation],
		Digest:     annotations[DevDeployDigestAnnotation],
		Branch:     annotations[DevDeployBranchAnnotation],
		Commit:     annotations[DevDeployCommitAnnotation],
		DeployedAt: annotations[DevDeployDeployedAnnotation],
		BackupDir:  filepath.Join(backupDir, namespace),
	}
	info.Dev = info.Image != ""
	if _, err := os.Stat(filepath.Join(info.BackupDir, devBackupCSVFile)); err == nil {
		info.BackupFound = true
	}

	pods, err := c.Kube.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err == nil {
		for i := range pods.Items {
			pod := &pods.Items[i]
			if pod.Status.Phase == "Succeeded" {
				continue
			}
			info.PodsTotal++
			if podReady(pod) {
				info.PodsReady++
			}
		}
	}
	info.RunningDigest = runningImageDigest(ctx, c, namespace, csv)

	switch {
	case info.Dev && info.Commit == "":
		info.Warnings = append(info.Warnings,
			"the running dev build records no commit; deploy with --repo or --commit to record one")
	case info.Dev && info.Digest == "":
		info.Warnings = append(info.Warnings,
			"the running dev build records no image digest; deploy with a wait to record one")
	}
	if info.Digest != "" && info.RunningDigest != "" && info.Digest != info.RunningDigest {
		info.Warnings = append(info.Warnings,
			"the running pods' digest differs from the recorded one; the tag moved or the rollout is incomplete")
	}
	return info, nil
}

// findHubCSV finds the installed O-Cloud Manager CSV for --status, where the
// bundle that names it is not at hand. A dev-deployed CSV wins, then the
// operator's usual package names.
func findHubCSV(ctx context.Context, c *kube.Clients, namespace string) (*unstructured.Unstructured, error) {
	originals, err := originalCSVs(ctx, c, namespace)
	if err != nil {
		return nil, err
	}
	if len(originals) == 0 {
		return nil, fmt.Errorf("no installed ClusterServiceVersion; is O-Cloud Manager installed?")
	}
	score := func(csv *unstructured.Unstructured) int {
		base := strings.ToLower(csvBaseName(csv.GetName()))
		switch {
		case csv.GetAnnotations()[DevDeployImageAnnotation] != "":
			return 3
		case strings.HasPrefix(base, "oran-o2ims"), strings.HasPrefix(base, "o-cloud-manager"):
			return 2
		default:
			return 0
		}
	}
	best := originals[0]
	for _, csv := range originals[1:] {
		if score(csv) > score(best) {
			best = csv
		}
	}
	return best, nil
}
