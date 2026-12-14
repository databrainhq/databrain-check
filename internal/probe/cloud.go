package probe

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Cloud says where the machine runs. It reads only the instance type and
// region from the cloud's local metadata service, which needs no keys. It never
// reads instance IDs, account IDs or credentials.
type Cloud struct {
	Provider     string `json:"provider"`
	InstanceType string `json:"instanceType,omitempty"`
	Region       string `json:"region,omitempty"`
	Kubernetes   bool   `json:"kubernetes"`
	ECSTask      bool   `json:"ecsTask"`
}

// DetectCloud asks each cloud's metadata service in turn, with a short timeout.
func DetectCloud(ctx context.Context) Cloud {
	c := Cloud{Provider: "none found (on premises, a laptop, or metadata is blocked)"}
	c.Kubernetes = os.Getenv("KUBERNETES_SERVICE_HOST") != ""
	c.ECSTask = os.Getenv("ECS_CONTAINER_METADATA_URI_V4") != "" || os.Getenv("ECS_CONTAINER_METADATA_URI") != ""
	cl := &http.Client{Timeout: 700 * time.Millisecond}

	if t := awsToken(ctx, cl); t != "" {
		get := func(p string) string {
			return fetch(ctx, cl, "http://169.254.169.254/latest/meta-data/"+p, map[string]string{"X-aws-ec2-metadata-token": t})
		}
		c.Provider, c.InstanceType, c.Region = "AWS", get("instance-type"), get("placement/region")
		return c
	}
	if mt := fetch(ctx, cl, "http://metadata.google.internal/computeMetadata/v1/instance/machine-type", map[string]string{"Metadata-Flavor": "Google"}); mt != "" {
		zone := fetch(ctx, cl, "http://metadata.google.internal/computeMetadata/v1/instance/zone", map[string]string{"Metadata-Flavor": "Google"})
		c.Provider, c.InstanceType, c.Region = "Google Cloud", last(mt), last(zone)
		return c
	}
	if az := fetch(ctx, cl, "http://169.254.169.254/metadata/instance/compute?api-version=2021-02-01", map[string]string{"Metadata": "true"}); az != "" {
		var v struct{ VMSize, Location string }
		if json.Unmarshal([]byte(az), &v) == nil && v.VMSize != "" {
			c.Provider, c.InstanceType, c.Region = "Azure", v.VMSize, v.Location
			return c
		}
	}
	if c.ECSTask {
		c.Provider = "AWS (ECS task)"
	}
	return c
}

func awsToken(ctx context.Context, cl *http.Client) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://169.254.169.254/latest/api/token", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("X-aws-ec2-metadata-token-ttl-seconds", "60")
	resp, err := cl.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return strings.TrimSpace(string(b))
}

func fetch(ctx context.Context, cl *http.Client, url string, hdr map[string]string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ""
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := cl.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return strings.TrimSpace(string(b))
}

func last(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}
