// Package config defines and validates the restorewitness drill file.
package config

import (
	"fmt"
	"os"

	"sigs.k8s.io/yaml"
)

// Required apiVersion and kind values, and field defaults.
const (
	APIVersion = "restorewitness.dev/v1alpha1"
	Kind       = "Drill"

	DefaultVeleroNamespace = "velero"
	DefaultPrefix          = "rw-"
	DefaultNetworkPolicy   = "deny-all"
	DefaultPodsReadyMin    = 1
	DefaultHTTPPath        = "/"
	DefaultHTTPScheme      = "http"
	DefaultHTTPStatus      = 200
)

// Drill is a restore drill definition.
type Drill struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   Meta   `json:"metadata"`
	Spec       Spec   `json:"spec"`
}

// Meta holds drill metadata.
type Meta struct {
	Name string `json:"name"`
}

// Spec is the drill body.
type Spec struct {
	Velero     VeleroSpec  `json:"velero"`
	Namespaces []string    `json:"namespaces"`
	Sandbox    SandboxSpec `json:"sandbox"`
	Restore    RestoreSpec `json:"restore"`
	Objectives Objectives  `json:"objectives"`
	Checks     []Check     `json:"checks"`
	Compliance []string    `json:"compliance,omitempty"`
}

// VeleroSpec selects the Velero namespace and backup.
type VeleroSpec struct {
	Namespace string    `json:"namespace"`
	Backup    BackupRef `json:"backup"`
}

// BackupRef names a backup or selects the latest one.
type BackupRef struct {
	Name       string      `json:"name,omitempty"`
	LatestFrom *LatestFrom `json:"latestFrom,omitempty"`
}

// LatestFrom selects the newest Completed backup by schedule or namespace.
type LatestFrom struct {
	Schedule          string `json:"schedule,omitempty"`
	IncludesNamespace string `json:"includesNamespace,omitempty"`
}

// SandboxSpec configures sandbox namespaces.
type SandboxSpec struct {
	Prefix        string `json:"prefix"`
	NetworkPolicy string `json:"networkPolicy"`
	Keep          bool   `json:"keep"`
}

// RestoreSpec tunes the Velero Restore.
type RestoreSpec struct {
	ExcludedResources []string `json:"excludedResources,omitempty"`
}

// Objectives are the RTO and RPO targets.
type Objectives struct {
	RTO Duration `json:"rto"`
	RPO Duration `json:"rpo"`
}

// Check is one verification; exactly one type field is set.
type Check struct {
	Name           string          `json:"name"`
	PodsReady      *PodsReady      `json:"podsReady,omitempty"`
	ResourceExists *ResourceExists `json:"resourceExists,omitempty"`
	Exec           *Exec           `json:"exec,omitempty"`
	HTTP           *HTTP           `json:"http,omitempty"`
}

// HTTP sends one GET to a matching pod through a port-forward and checks the response.
type HTTP struct {
	Namespace string     `json:"namespace"`
	Selector  string     `json:"selector"`
	Port      int        `json:"port"`
	Path      string     `json:"path,omitempty"`
	Scheme    string     `json:"scheme,omitempty"`
	Expect    HTTPExpect `json:"expect"`
	Redact    bool       `json:"redact"`
}

// HTTPExpect is the expected HTTP response.
type HTTPExpect struct {
	Status    int    `json:"status,omitempty"`
	BodyRegex string `json:"bodyRegex,omitempty"`
}

// PodsReady asserts enough Ready pods match a selector.
type PodsReady struct {
	Namespace string `json:"namespace"`
	Selector  string `json:"selector"`
	Min       int    `json:"min"`
}

// ResourceExists asserts a named object exists.
type ResourceExists struct {
	Namespace  string `json:"namespace"`
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
}

// Exec runs a command in a matching pod and checks its output.
type Exec struct {
	Namespace string     `json:"namespace"`
	Selector  string     `json:"selector"`
	Container string     `json:"container,omitempty"`
	Command   []string   `json:"command"`
	Expect    ExecExpect `json:"expect"`
	Redact    bool       `json:"redact"`
}

// ExecExpect is the expected exec result.
type ExecExpect struct {
	ExitCode    int    `json:"exitCode"`
	StdoutRegex string `json:"stdoutRegex,omitempty"`
}

// Type returns podsReady, resourceExists, exec, http, or "" when no (or more than one) type is set.
func (c Check) Type() string {
	var t []string
	if c.PodsReady != nil {
		t = append(t, "podsReady")
	}
	if c.ResourceExists != nil {
		t = append(t, "resourceExists")
	}
	if c.Exec != nil {
		t = append(t, "exec")
	}
	if c.HTTP != nil {
		t = append(t, "http")
	}
	if len(t) != 1 {
		return ""
	}
	return t[0]
}

// Parse decodes a drill file strictly (unknown fields rejected), applies defaults and validates.
func Parse(data []byte) (*Drill, error) {
	var d Drill
	if err := yaml.UnmarshalStrict(data, &d); err != nil {
		return nil, fmt.Errorf("parse drill: %w", err)
	}
	applyDefaults(&d)
	if err := Validate(&d); err != nil {
		return nil, err
	}
	return &d, nil
}

// Load reads and parses the drill file at path.
func Load(path string) (*Drill, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read drill: %w", err)
	}
	return Parse(data)
}

func applyDefaults(d *Drill) {
	if d.Spec.Velero.Namespace == "" {
		d.Spec.Velero.Namespace = DefaultVeleroNamespace
	}
	if d.Spec.Sandbox.Prefix == "" {
		d.Spec.Sandbox.Prefix = DefaultPrefix
	}
	if d.Spec.Sandbox.NetworkPolicy == "" {
		d.Spec.Sandbox.NetworkPolicy = DefaultNetworkPolicy
	}
	for i := range d.Spec.Checks {
		if p := d.Spec.Checks[i].PodsReady; p != nil && p.Min == 0 {
			p.Min = DefaultPodsReadyMin
		}
		if h := d.Spec.Checks[i].HTTP; h != nil {
			if h.Path == "" {
				h.Path = DefaultHTTPPath
			}
			if h.Scheme == "" {
				h.Scheme = DefaultHTTPScheme
			}
			if h.Expect.Status == 0 {
				h.Expect.Status = DefaultHTTPStatus
			}
		}
	}
}
