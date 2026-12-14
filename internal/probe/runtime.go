package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/databrainhq/databrain-check/internal/redact"
)

// Service is one running Databrain service found on a platform.
type Service struct {
	Platform  string            `json:"platform"`            // docker, kubernetes, ecs
	Group     string            `json:"group"`               // compose project, namespace or ECS cluster
	Name      string            `json:"name"`                // container, workload or ECS service
	Component string            `json:"component"`           // app, express, hasura, forecast, csv, mcp, other
	Image     string            `json:"image"`               // image without registry host
	Registry  string            `json:"registry"`            // where the image comes from
	Tag       string            `json:"tag"`                 //
	Replicas  int               `json:"replicas"`            //
	EnvNames  []string          `json:"envNames"`            // names only
	EnvSafe   map[string]string `json:"envValues,omitempty"` // only the non-secret settings below

	// Where the service is defined, so a runbook can name it. None of these are secret.
	Kind           string   `json:"kind,omitempty"`             // Kubernetes: deployment, statefulset, cronjob, job
	Workload       string   `json:"workload,omitempty"`         // Kubernetes workload name
	Container      string   `json:"container,omitempty"`        // container name inside the workload or task
	Init           bool     `json:"init,omitempty"`             // a Kubernetes init container, not a serving one
	Release        string   `json:"release,omitempty"`          // Helm release that manages the workload
	ReleaseNS      string   `json:"releaseNamespace,omitempty"` // namespace that stores that release, when the annotation names one
	ComposeService string   `json:"composeService,omitempty"`   // Compose service name
	ComposeDir     string   `json:"composeDir,omitempty"`       // folder Compose runs in
	ComposeFiles   []string `json:"composeFiles,omitempty"`     // Compose files, in order
	TaskDefinition string   `json:"taskDefinition,omitempty"`   // ECS task definition ARN in use
	ExecEnabled    *bool    `json:"execEnabled,omitempty"`      // ECS Exec on the service
}

// HelmRelease is one Helm release in a namespace that runs Databrain.
type HelmRelease struct {
	Name         string `json:"name"`
	Namespace    string `json:"namespace"`
	Chart        string `json:"chart"`        // chart name without the version
	ChartVersion string `json:"chartVersion"` //
	AppVersion   string `json:"appVersion,omitempty"`
	Revision     string `json:"revision,omitempty"`
	Status       string `json:"status,omitempty"`
}

// Only these settings are copied with their value. URLs lose any user and password.
var safeEnv = map[string]bool{
	"HOSTED_APP_URL": true, "APP_URL": true, "DBN_KEYCLOAK": true, "IS_ENABLE_SCHEDULE_REPORT": true,
	"TENANT_SCOPE_MODE": true, "DATABRAIN_LICENSE_CHECK_IN": true, "NODE_ENV": true,
	"ALLOW_LEGACY_FULL_OPTION_LIST": true, "ALLOW_LEGACY_LAYOUT_WRITE": true,
	"HASURA_GRAPHQL_DATABASE_URL": true, "HASURA_GRAPHQL_METADATA_DATABASE_URL": true, "DATABASE_URL": true,
}

// componentRe finds the Databrain component in an image name.
var componentRe = regexp.MustCompile(`dbn-(app|express|hasura-cdb-migration|hasura-cdb|hasura|forecast|csv|mcp)`)

// databrainImageRe matches a Databrain image: a repository path segment named
// databrain, or an image named after a Databrain component (with an optional
// suffix such as -multix), and nothing that only contains those letters
// (notdatabrain/worker, dbn-application-monitor). The runbook's IMAGES shell
// pattern is the same rule.
var databrainImageRe = regexp.MustCompile(`(^|/)databrain/|(^|/)dbn-(app|express|hasura-cdb-migration|hasura-cdb|hasura|forecast|csv|mcp)(-[a-z0-9]+)*(:|@|$)`)

// IsDatabrainImage reports whether an image reference is a Databrain image.
func IsDatabrainImage(img string) bool {
	return databrainImageRe.MatchString(img)
}

// SplitImage splits "host/path/name:tag" into registry, name and tag.
func SplitImage(ref string) (registry, name, tag string) {
	ref = strings.SplitN(ref, "@", 2)[0]
	name, tag = ref, "latest"
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		name, tag = ref[:i], ref[i+1:]
	}
	registry = "docker.io"
	if parts := strings.SplitN(name, "/", 2); len(parts) == 2 && strings.ContainsAny(parts[0], ".:") {
		registry, name = parts[0], parts[1]
	}
	return
}

func component(img string) string {
	if m := componentRe.FindStringSubmatch(img); m != nil {
		return m[1]
	}
	return "other"
}

func newService(platform, group, name, image string, replicas int, env map[string]string) Service {
	reg, img, tag := SplitImage(image)
	s := Service{Platform: platform, Group: group, Name: name, Component: component(img), Image: img, Registry: reg, Tag: tag, Replicas: replicas, EnvSafe: map[string]string{}}
	for k, v := range env {
		s.EnvNames = append(s.EnvNames, k)
		if safeEnv[k] && v != "" {
			if strings.Contains(v, "://") {
				v = redact.URL(v)
			}
			s.EnvSafe[k] = v
		}
	}
	sort.Strings(s.EnvNames)
	return s
}

func run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if _, err := exec.LookPath(name); err != nil {
		return nil, err
	}
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(c, name, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, fmt.Errorf("%s %s: %v %s", name, strings.Join(args[:min(2, len(args))], " "), err, msg)
	}
	return out.Bytes(), nil
}

// Docker lists running Databrain containers through the docker CLI.
func Docker(ctx context.Context) ([]Service, string, error) {
	ver, err := run(ctx, "docker", "version", "--format", "{{.Server.Version}}")
	if err != nil {
		return nil, "", err
	}
	info := "Docker " + strings.TrimSpace(string(ver))
	if cv, err := run(ctx, "docker", "compose", "version", "--short"); err == nil {
		info += ", Compose " + strings.TrimSpace(string(cv))
	}
	out, err := run(ctx, "docker", "ps", "--no-trunc", "--format", "{{json .}}")
	if err != nil {
		return nil, info, err
	}
	var svcs []Service
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		var c struct{ ID, Image, Names, Labels string }
		if json.Unmarshal([]byte(line), &c) != nil || !IsDatabrainImage(c.Image) {
			continue
		}
		group := "(no compose project)"
		var composeSvc, composeDir string
		var composeFiles []string
		// docker ps joins labels with commas, and the config_files label holds a
		// comma-separated list itself: a piece with no "=" continues the last label.
		prev := ""
		for _, l := range strings.Split(c.Labels, ",") {
			k, v, ok := strings.Cut(l, "=")
			if !ok {
				if prev == "com.docker.compose.project.config_files" && l != "" {
					composeFiles = append(composeFiles, l)
				}
				continue
			}
			prev = k
			switch k {
			case "com.docker.compose.project":
				group = v
			case "com.docker.compose.service":
				composeSvc = v
			case "com.docker.compose.project.working_dir":
				composeDir = v
			case "com.docker.compose.project.config_files":
				composeFiles = append(composeFiles, v)
			}
		}
		env := map[string]string{}
		if eb, err := run(ctx, "docker", "inspect", "--format", "{{json .Config.Env}}", c.ID); err == nil {
			var list []string
			_ = json.Unmarshal(eb, &list)
			for _, kv := range list {
				k, v, _ := strings.Cut(kv, "=")
				env[k] = v
			}
		}
		s := newService("docker", group, c.Names, c.Image, 1, env)
		s.ComposeService, s.ComposeDir, s.ComposeFiles = composeSvc, composeDir, composeFiles
		svcs = append(svcs, s)
	}
	return svcs, info, nil
}

// Kubernetes lists Databrain workloads through kubectl, in one namespace or all.
func Kubernetes(ctx context.Context, namespace string) ([]Service, map[string]string, error) {
	facts := map[string]string{}
	if v, err := run(ctx, "kubectl", "version", "-o", "json"); err == nil {
		var kv struct {
			ServerVersion struct{ GitVersion string } `json:"serverVersion"`
		}
		_ = json.Unmarshal(v, &kv)
		facts["server"] = kv.ServerVersion.GitVersion
	}
	if c, err := run(ctx, "kubectl", "config", "current-context"); err == nil {
		facts["context"] = strings.TrimSpace(string(c))
	}
	if _, err := run(ctx, "kubectl", "get", "--raw", "/apis/route.openshift.io/v1"); err == nil {
		facts["openshift"] = "yes"
	}
	scope := []string{"--all-namespaces"}
	if namespace != "" {
		scope = []string{"-n", namespace}
	}
	out, err := run(ctx, "kubectl", append([]string{"get", "deployments,statefulsets,daemonsets,jobs,cronjobs", "-o", "json"}, scope...)...)
	if err != nil {
		return nil, facts, err
	}
	type container struct {
		Name, Image string
		Env         []struct {
			Name      string `json:"name"`
			Value     string `json:"value"`
			ValueFrom any    `json:"valueFrom"`
		} `json:"env"`
	}
	type podSpec struct {
		Containers     []container `json:"containers"`
		InitContainers []container `json:"initContainers"`
	}
	var list struct {
		Items []struct {
			Kind     string
			Metadata struct {
				Name, Namespace string
				Labels          map[string]string `json:"labels"`
				Annotations     map[string]string `json:"annotations"`
			}
			Spec struct {
				Replicas *int `json:"replicas"`
				Template struct {
					Spec podSpec `json:"spec"`
				} `json:"template"`
				JobTemplate struct {
					Spec struct {
						Template struct {
							Spec podSpec `json:"spec"`
						} `json:"template"`
					} `json:"spec"`
				} `json:"jobTemplate"`
			}
		}
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, facts, err
	}
	var svcs []Service
	nsSeen := map[string]bool{}
	for _, it := range list.Items {
		ps := it.Spec.Template.Spec
		if it.Kind == "CronJob" {
			ps = it.Spec.JobTemplate.Spec.Template.Spec
		}
		reps := 1
		if it.Spec.Replicas != nil {
			reps = *it.Spec.Replicas
		}
		for i, c := range append(ps.Containers, ps.InitContainers...) {
			if !IsDatabrainImage(c.Image) {
				continue
			}
			env := map[string]string{}
			for _, e := range c.Env {
				env[e.Name] = e.Value // valueFrom (secrets) stays empty
			}
			s := newService("kubernetes", it.Metadata.Namespace, strings.ToLower(it.Kind)+"/"+it.Metadata.Name+"/"+c.Name, c.Image, reps, env)
			s.Kind, s.Workload, s.Container, s.Init = strings.ToLower(it.Kind), it.Metadata.Name, c.Name, i >= len(ps.Containers)
			s.Release = it.Metadata.Annotations["meta.helm.sh/release-name"]
			s.ReleaseNS = it.Metadata.Annotations["meta.helm.sh/release-namespace"]
			if s.Release == "" && it.Metadata.Labels["app.kubernetes.io/managed-by"] == "Helm" {
				s.Release = it.Metadata.Labels["app.kubernetes.io/instance"]
			}
			svcs = append(svcs, s)
			nsSeen[it.Metadata.Namespace] = true
		}
	}
	for ns := range nsSeen {
		if ing, err := run(ctx, "kubectl", "get", "ingress", "-n", ns, "-o", "name"); err == nil {
			n := len(strings.Fields(string(ing)))
			facts["ingresses in "+ns] = fmt.Sprint(n)
		}
	}
	return svcs, facts, nil
}

// ECS lists Databrain services in Amazon ECS through the aws CLI and the
// caller's own read access. It runs only when asked for (--ecs).
func ECS(ctx context.Context, cluster, region string) ([]Service, error) {
	base := []string{"--output", "json"}
	if region != "" {
		base = append(base, "--region", region)
	}
	aws := func(args ...string) ([]byte, error) { return run(ctx, "aws", append(args, base...)...) }
	clusters := []string{cluster}
	if cluster == "" || cluster == "all" {
		out, err := aws("ecs", "list-clusters")
		if err != nil {
			return nil, err
		}
		var v struct{ ClusterArns []string }
		_ = json.Unmarshal(out, &v)
		clusters = v.ClusterArns
	}
	var svcs []Service
	var unread []string
	for _, cl := range clusters {
		out, err := aws("ecs", "list-services", "--cluster", cl)
		if err != nil {
			return svcs, err
		}
		var ls struct{ ServiceArns []string }
		_ = json.Unmarshal(out, &ls)
		for i := 0; i < len(ls.ServiceArns); i += 10 {
			batch := ls.ServiceArns[i:min(i+10, len(ls.ServiceArns))]
			out, err := aws(append([]string{"ecs", "describe-services", "--cluster", cl, "--services"}, batch...)...)
			if err != nil {
				return svcs, err
			}
			var ds struct {
				Services []struct {
					ServiceName          string
					TaskDefinition       string
					DesiredCount         int
					EnableExecuteCommand bool
					SchedulingStrategy   string
				}
				Failures []struct{ Arn, Reason string }
			}
			_ = json.Unmarshal(out, &ds)
			for _, f := range ds.Failures {
				unread = append(unread, last(f.Arn)+" ("+f.Reason+")")
			}
			for _, s := range ds.Services {
				out, err := aws("ecs", "describe-task-definition", "--task-definition", s.TaskDefinition)
				if err != nil {
					unread = append(unread, s.ServiceName)
					continue
				}
				var td struct {
					TaskDefinition struct {
						ContainerDefinitions []struct {
							Name, Image string
							Environment []struct{ Name, Value string }
							Secrets     []struct{ Name string }
						}
					}
				}
				_ = json.Unmarshal(out, &td)
				for _, c := range td.TaskDefinition.ContainerDefinitions {
					if !IsDatabrainImage(c.Image) {
						continue
					}
					env := map[string]string{}
					for _, e := range c.Environment {
						env[e.Name] = e.Value
					}
					for _, e := range c.Secrets {
						env[e.Name] = ""
					}
					sv := newService("ecs", last(cl), s.ServiceName+"/"+c.Name, c.Image, s.DesiredCount, env)
					exec := s.EnableExecuteCommand
					sv.Workload, sv.Container, sv.TaskDefinition, sv.ExecEnabled = s.ServiceName, c.Name, s.TaskDefinition, &exec
					if s.SchedulingStrategy == "DAEMON" {
						sv.Kind = "daemon"
					}
					svcs = append(svcs, sv)
				}
			}
		}
	}
	if len(unread) > 0 {
		return svcs, fmt.Errorf("could not read these services or their task definitions: %s", strings.Join(unread, ", "))
	}
	return svcs, nil
}

var chartVersionRe = regexp.MustCompile(`^(.+)-(v?[0-9]+\.[0-9]+\.[0-9]+.*)$`)

// HelmReleases lists the Helm releases in the given namespaces. It needs helm and
// read access to the release Secrets; without either it returns nothing.
func HelmReleases(ctx context.Context, namespaces []string) ([]HelmRelease, error) {
	var all []HelmRelease
	for _, ns := range namespaces {
		out, err := run(ctx, "helm", "list", "-n", ns, "-o", "json")
		if err != nil {
			return all, err
		}
		var list []struct {
			Name, Namespace, Revision, Status, Chart string
			AppVersion                               string `json:"app_version"`
		}
		if err := json.Unmarshal(out, &list); err != nil {
			return all, err
		}
		for _, h := range list {
			name, ver := h.Chart, ""
			if m := chartVersionRe.FindStringSubmatch(h.Chart); m != nil {
				name, ver = m[1], m[2]
			}
			all = append(all, HelmRelease{Name: h.Name, Namespace: h.Namespace, Chart: name, ChartVersion: ver,
				AppVersion: h.AppVersion, Revision: h.Revision, Status: h.Status})
		}
	}
	return all, nil
}
