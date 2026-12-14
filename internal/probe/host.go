// Package probe reads facts about the machine, the container platform and the
// network. Every probe only reads.
package probe

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/koushik-databrain/databrain-check/internal/report"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
)

const gib = 1 << 30

// Host is what this machine has.
type Host struct {
	OS        string  `json:"os"`
	Platform  string  `json:"platform,omitempty"`
	Arch      string  `json:"arch"`
	CPUs      int     `json:"cpus"`
	CPUModel  string  `json:"cpuModel,omitempty"`
	MemGiB    float64 `json:"memGiB"`
	CgroupGiB float64 `json:"containerLimitGiB,omitempty"`
	DiskPath  string  `json:"diskPath"`
	DiskFree  float64 `json:"diskFreeGiB"`
	DiskTotal float64 `json:"diskTotalGiB"`
	InDocker  bool    `json:"insideContainer"`
}

// ReadHost reads CPU, memory and disk for the given path.
func ReadHost(ctx context.Context, diskPath string) Host {
	h := Host{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(), DiskPath: diskPath}
	if info, err := host.InfoWithContext(ctx); err == nil {
		h.Platform = strings.TrimSpace(info.Platform + " " + info.PlatformVersion)
	}
	if ci, err := cpu.InfoWithContext(ctx); err == nil && len(ci) > 0 {
		h.CPUModel = ci[0].ModelName
	}
	if vm, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		h.MemGiB = round(float64(vm.Total) / gib)
	}
	h.CgroupGiB = cgroupLimitGiB()
	if du, err := disk.UsageWithContext(ctx, diskPath); err == nil {
		h.DiskFree = round(float64(du.Free) / gib)
		h.DiskTotal = round(float64(du.Total) / gib)
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		h.InDocker = true
	}
	return h
}

// cgroupLimitGiB returns the container memory limit on Linux, or 0 when there is none.
func cgroupLimitGiB() float64 {
	for _, p := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		v := strings.TrimSpace(string(b))
		if v == "max" {
			return 0
		}
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || n <= 0 || n > 1<<50 {
			return 0
		}
		return round(n / gib)
	}
	return 0
}

func round(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

// AddHostChecks judges the machine against what Databrain needs.
// minCPU and minGiB come from the 2.0 rehearsal: 2 vCPU and 8 GiB.
func AddHostChecks(s *report.Section, h Host, minDiskGiB float64) {
	s.Add(report.Check{ID: "host.platform", Title: "Machine", Status: report.Info,
		Detail: fmt.Sprintf("%s %s, %s", h.OS, h.Arch, h.Platform), Data: h})

	switch h.Arch {
	case "amd64", "arm64":
		s.Add(report.Check{ID: "host.arch", Title: "CPU type", Status: report.Pass, Detail: h.Arch + ": Databrain publishes images for it"})
	default:
		s.Add(report.Check{ID: "host.arch", Title: "CPU type", Status: report.Fail, Detail: h.Arch,
			Fix: "Databrain images run on amd64 (x86-64) and arm64 only."})
	}

	cpuSt, cpuFix := report.Pass, ""
	if h.CPUs < 2 {
		cpuSt, cpuFix = report.Fail, "Use at least 2 vCPU. 4 vCPU is better for busy dashboards."
	} else if h.CPUs < 4 {
		cpuSt, cpuFix = report.Warn, "2 vCPU works for a small install. Use 4 or more for many users or heavy reports."
	}
	s.Add(report.Check{ID: "host.cpu", Title: "CPU", Status: cpuSt, Detail: fmt.Sprintf("%d vCPU", h.CPUs), Fix: cpuFix})

	memory := h.MemGiB
	note := ""
	if h.CgroupGiB > 0 && h.CgroupGiB < memory {
		memory, note = h.CgroupGiB, " (container limit)"
	}
	memSt, memFix := report.Pass, ""
	if memory < 4 {
		memSt, memFix = report.Fail, "Use at least 8 GiB of memory for all Databrain services together."
	} else if memory < 7.5 {
		memSt, memFix = report.Warn, "8 GiB is the tested size for all services on one machine."
	}
	s.Add(report.Check{ID: "host.memory", Title: "Memory", Status: memSt, Detail: fmt.Sprintf("%.1f GiB%s", memory, note), Fix: memFix})

	diskSt, diskFix := report.Pass, ""
	if h.DiskTotal == 0 {
		diskSt = report.Skip
	} else if h.DiskFree < minDiskGiB {
		diskSt, diskFix = report.Warn, fmt.Sprintf("Keep at least %.0f GiB free on %s for images, a backup and a test restore.", minDiskGiB, h.DiskPath)
	}
	s.Add(report.Check{ID: "host.disk", Title: "Free disk", Status: diskSt,
		Detail: fmt.Sprintf("%.1f GiB free of %.1f GiB on %s", h.DiskFree, h.DiskTotal, h.DiskPath), Fix: diskFix})
}
