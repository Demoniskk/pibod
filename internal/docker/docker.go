// Package docker wraps the official Docker client for container and image management.
package docker

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

var reRef = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

// ValidRef accepts container IDs and names only, so nothing odd reaches the API path.
func ValidRef(s string) bool { return reRef.MatchString(s) }

type Docker struct{ c *client.Client }

func New() (*Docker, error) {
	c, err := client.New(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, err
	}
	return &Docker{c: c}, nil
}

type Container struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Image   string   `json:"image"`
	State   string   `json:"state"`  // running, exited, …
	Status  string   `json:"status"` // "Up 3 hours", …
	Health  string   `json:"health,omitempty"`
	Created int64    `json:"created"`
	Ports   []string `json:"ports"`
	Project string   `json:"project,omitempty"` // compose project

	HostNetwork bool `json:"-"` // ports come from HostPorts, not from Docker
}

func (d *Docker) List(ctx context.Context) ([]Container, error) {
	res, err := d.c.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	out := make([]Container, 0, len(res.Items))
	for _, s := range res.Items {
		c := Container{ID: s.ID[:12], Image: s.Image, State: string(s.State), Status: s.Status, Created: s.Created, Project: s.Labels["com.docker.compose.project"], Ports: []string{}}
		if len(s.Names) > 0 {
			c.Name = strings.TrimPrefix(s.Names[0], "/")
		}
		if s.Health != nil && s.Health.Status != "none" {
			c.Health = string(s.Health.Status)
		}
		for _, p := range s.Ports {
			if p.PublicPort != 0 {
				c.Ports = append(c.Ports, fmt.Sprintf("%d→%d/%s", p.PublicPort, p.PrivatePort, p.Type))
			}
		}
		slices.Sort(c.Ports)
		c.Ports = slices.Compact(c.Ports) // IPv4 and IPv6 bindings show up twice
		// host network has no mappings: every port it opens is on the Pi itself
		if s.HostConfig.NetworkMode == "host" {
			c.Ports, c.HostNetwork = []string{"host network"}, true
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b Container) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

type Stats struct {
	ID       string  `json:"id"`
	CPU      float64 `json:"cpu"` // % of the whole machine × cores, like `docker stats`
	MemUsed  uint64  `json:"mem_used"`
	MemLimit uint64  `json:"mem_limit"`
}

// CalcStats turns one stats sample (with previous sample) into CPU % and memory, like `docker stats`.
func CalcStats(id string, s container.StatsResponse) Stats {
	st := Stats{ID: id, MemLimit: s.MemoryStats.Limit, MemUsed: s.MemoryStats.Usage}
	if inactive, ok := s.MemoryStats.Stats["inactive_file"]; ok && inactive < st.MemUsed {
		st.MemUsed -= inactive // cgroup v2: page cache isn't really "used"
	}
	cpuDelta := float64(s.CPUStats.CPUUsage.TotalUsage) - float64(s.PreCPUStats.CPUUsage.TotalUsage)
	sysDelta := float64(s.CPUStats.SystemUsage) - float64(s.PreCPUStats.SystemUsage)
	if cpuDelta > 0 && sysDelta > 0 {
		st.CPU = cpuDelta / sysDelta * float64(s.CPUStats.OnlineCPUs) * 100
	}
	return st
}

// AllStats samples every running container in parallel (each sample takes ~1 s in the daemon).
func (d *Docker) AllStats(ctx context.Context) ([]Stats, error) {
	res, err := d.c.ContainerList(ctx, client.ContainerListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]Stats, len(res.Items))
	var wg sync.WaitGroup
	for i, s := range res.Items {
		wg.Go(func() {
			out[i].ID = s.ID[:12]
			r, err := d.c.ContainerStats(ctx, s.ID, client.ContainerStatsOptions{IncludePreviousSample: true})
			if err != nil {
				return
			}
			defer r.Body.Close()
			var sr container.StatsResponse
			if json.NewDecoder(r.Body).Decode(&sr) == nil {
				out[i] = CalcStats(s.ID[:12], sr)
			}
		})
	}
	wg.Wait()
	return out, nil
}

func (d *Docker) Start(ctx context.Context, id string) error {
	_, err := d.c.ContainerStart(ctx, id, client.ContainerStartOptions{})
	return err
}

func (d *Docker) Stop(ctx context.Context, id string) error {
	_, err := d.c.ContainerStop(ctx, id, client.ContainerStopOptions{})
	return err
}

func (d *Docker) Restart(ctx context.Context, id string) error {
	_, err := d.c.ContainerRestart(ctx, id, client.ContainerRestartOptions{})
	return err
}

// Remove deletes a stopped container. Volumes are kept; running containers are refused by the daemon.
func (d *Docker) Remove(ctx context.Context, id string) error {
	_, err := d.c.ContainerRemove(ctx, id, client.ContainerRemoveOptions{})
	return err
}

// Logs calls line for each log line until ctx ends (follow) or the log ends.
func (d *Docker) Logs(ctx context.Context, id string, tail int, follow bool, line func(string) error) error {
	insp, err := d.c.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	rc, err := d.c.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: follow, Tail: fmt.Sprint(tail), Timestamps: true})
	if err != nil {
		return err
	}
	defer rc.Close()
	pr, pw := io.Pipe()
	go func() {
		var err error
		if insp.Container.Config != nil && insp.Container.Config.Tty {
			_, err = io.Copy(pw, rc) // TTY containers have one raw stream
		} else {
			_, err = stdcopy.StdCopy(pw, pw, rc)
		}
		pw.CloseWithError(err)
	}()
	sc := bufio.NewScanner(pr)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		if err := line(sc.Text()); err != nil {
			pr.CloseWithError(err)
			return err
		}
	}
	return sc.Err()
}

type Image struct {
	ID      string   `json:"id"`
	Tags    []string `json:"tags"`
	Size    int64    `json:"size"`
	Created int64    `json:"created"`
	InUse   int64    `json:"in_use"` // containers using it
}

func (d *Docker) Images(ctx context.Context) ([]Image, error) {
	res, err := d.c.ImageList(ctx, client.ImageListOptions{})
	if err != nil {
		return nil, err
	}
	cs, err := d.c.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	use := map[string]int64{}
	for _, c := range cs.Items {
		use[c.ImageID]++
	}
	out := make([]Image, 0, len(res.Items))
	for _, s := range res.Items {
		tags := s.RepoTags
		if tags == nil {
			tags = []string{}
		}
		out = append(out, Image{ID: strings.TrimPrefix(s.ID, "sha256:")[:12], Tags: tags, Size: s.Size, Created: s.Created, InUse: use[s.ID]})
	}
	slices.SortFunc(out, func(a, b Image) int { return int(b.Created - a.Created) })
	return out, nil
}

// Pull pulls an image and waits for it to finish.
func (d *Docker) Pull(ctx context.Context, ref string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	r, err := d.c.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return err
	}
	return r.Wait(ctx)
}

// Prune removes dangling images, or every image not used by a container when all is true.
func (d *Docker) Prune(ctx context.Context, all bool) (reclaimed uint64, err error) {
	f := client.Filters{}.Add("dangling", fmt.Sprint(!all))
	res, err := d.c.ImagePrune(ctx, client.ImagePruneOptions{Filters: f})
	return res.Report.SpaceReclaimed, err
}

// Volumes returns the names of all Docker volumes.
func (d *Docker) Volumes(ctx context.Context) ([]string, error) {
	res, err := d.c.VolumeList(ctx, client.VolumeListOptions{})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(res.Items))
	for _, v := range res.Items {
		names = append(names, v.Name)
	}
	slices.Sort(names)
	return names, nil
}
