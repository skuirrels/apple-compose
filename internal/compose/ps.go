package compose

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/skuirrels/apple-compose/internal/engine"
	"github.com/skuirrels/apple-compose/internal/project"
	"github.com/skuirrels/apple-compose/internal/ui"
)

// PsOptions configure Ps.
type PsOptions struct {
	Services     []string
	All          bool
	Status       []string
	Quiet        bool
	ServicesOnly bool
	Format       string
	Orphans      bool
	Health       bool
	NoTrunc      bool
}

// PsRow is one container of the project.
type PsRow struct {
	Name      string            `json:"Name"`
	Service   string            `json:"Service"`
	Image     string            `json:"Image"`
	Command   string            `json:"Command"`
	Project   string            `json:"Project"`
	State     string            `json:"State"`
	Status    string            `json:"Status"`
	Restarts  int               `json:"Restarts"`
	Health    string            `json:"Health"`
	ExitCode  int               `json:"ExitCode"`
	Created   time.Time         `json:"Created"`
	Ports     []string          `json:"Ports"`
	Networks  map[string]string `json:"Networks"`
	Labels    map[string]string `json:"Labels"`
	OneOff    bool              `json:"OneOff"`
	IPAddress string            `json:"IPAddress"`

	Publishers []Publisher `json:"Publishers"`
	Mounts     []string    `json:"Mounts"`
}

// Publisher is one published port in Docker's JSON.
type Publisher struct {
	URL           string `json:"URL"`
	TargetPort    int    `json:"TargetPort"`
	PublishedPort int    `json:"PublishedPort"`
	Protocol      string `json:"Protocol"`
}

// PsView is a PsRow in the shape Docker's `ps --format` exposes, where most
// fields are text. Restarts and IPAddress are additions.
type PsView struct {
	Command      string
	CreatedAt    string
	ExitCode     int
	Health       string
	ID           string
	Image        string
	Labels       string
	LocalVolumes string
	Mounts       string
	Name         string
	Names        string
	Networks     string
	Ports        string
	Project      string
	Publishers   []Publisher
	RunningFor   string
	Service      string
	State        string
	Status       string
	Restarts     int
	IPAddress    string

	labels map[string]string
}

// Label returns one label, for templates such as {{.Label "key"}}.
func (v PsView) Label(name string) string { return v.labels[name] }

func (row PsRow) view(noTrunc bool) PsView {
	command := quoteCommand(row.Command)
	if noTrunc {
		command = `"` + row.Command + `"`
	}
	var labels []string
	for _, k := range slices.Sorted(maps.Keys(row.Labels)) {
		labels = append(labels, k+"="+row.Labels[k])
	}
	publishers := row.Publishers
	if publishers == nil {
		publishers = []Publisher{}
	}
	return PsView{
		Command: command, CreatedAt: row.Created.Local().Format("2006-01-02 15:04:05 -0700 MST"),
		ExitCode: row.ExitCode, Health: row.Health, ID: row.Name, Image: row.Image,
		Labels: strings.Join(labels, ","), LocalVolumes: "0", Mounts: strings.Join(row.Mounts, ","),
		Name: row.Name, Names: row.Name, Networks: strings.Join(slices.Sorted(maps.Keys(row.Networks)), ","),
		Ports: strings.Join(row.Ports, ", "), Project: row.Project, Publishers: publishers,
		RunningFor: ui.HumanDuration(time.Since(row.Created)) + " ago", Service: row.Service,
		State: row.State, Status: row.Status, Restarts: row.Restarts, IPAddress: row.IPAddress,
		labels: row.Labels,
	}
}

// Rows collects the project's containers as PsRows.
func (r *Runner) Rows(ctx context.Context, o PsOptions) ([]PsRow, error) {
	cs, err := r.containers(ctx, o.All || len(o.Status) > 0)
	if err != nil {
		return nil, err
	}
	cs = serviceContainers(cs, o.Services, true)
	if known := r.Project.AllServices(); !o.Orphans && len(known) > 0 {
		cs = slices.DeleteFunc(cs, func(c engine.Container) bool {
			_, ok := known[c.Label(project.LabelService)]
			return !ok
		})
	}
	var rows []PsRow
	for i := range cs {
		c := &cs[i]
		svc := c.Label(project.LabelService)
		state := c.Status.State
		if state == "stopped" {
			state = "exited"
		}
		if len(o.Status) > 0 && !containsString(o.Status, state) {
			continue
		}
		row := PsRow{
			Name:      c.ID,
			Service:   svc,
			Image:     ui.DisplayImage(c.Configuration.Image.Reference),
			Command:   c.Command(),
			Project:   r.Project.Name,
			State:     state,
			Created:   c.Configuration.CreationDate,
			Labels:    c.Configuration.Labels,
			OneOff:    c.Label(project.LabelOneOff) == "True",
			Networks:  map[string]string{},
			IPAddress: c.PrimaryIP(),
		}
		for _, n := range c.Status.Networks {
			row.Networks[n.Network] = n.IP()
		}
		for _, p := range c.Configuration.PublishedPorts {
			addr := p.HostAddress
			if addr == "" {
				addr = "0.0.0.0"
			}
			row.Publishers = append(row.Publishers, Publisher{URL: addr, TargetPort: p.ContainerPort, PublishedPort: p.HostPort, Protocol: p.Proto})
			row.Ports = append(row.Ports, fmt.Sprintf("%s:%d->%d/%s", addr, p.HostPort, p.ContainerPort, p.Proto))
		}
		row.Mounts = c.MountSources()
		row.Restarts = restartCount(r.Project.Name, c.ID)
		switch state {
		case "running":
			row.Status = "Up " + ui.HumanDuration(time.Since(c.Status.StartedDate))
			if row.Restarts > 0 {
				row.Status += fmt.Sprintf(" (restarted %d)", row.Restarts)
			}
			if o.Health {
				if s, err := r.Project.GetService(svc); err == nil {
					row.Health = string(r.CheckHealth(ctx, c, s))
					if row.Health != "" {
						row.Status += " (" + row.Health + ")"
					}
				}
			}
		case "exited":
			code, ok := r.recordedExit(c.ID)
			if ok {
				row.ExitCode = code
				row.Status = fmt.Sprintf("Exited (%d)", code)
			} else {
				row.Status = "Exited"
			}
		default:
			row.Status = ui.Capitalise(state)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// Ps prints the project's containers.
func (r *Runner) Ps(ctx context.Context, o PsOptions) error {
	rows, err := r.Rows(ctx, o)
	if err != nil {
		return err
	}
	out := r.Console.Out
	switch {
	case o.Quiet:
		for _, row := range rows {
			fmt.Fprintln(out, row.Name)
		}
	case o.ServicesOnly:
		seen := map[string]bool{}
		var names []string
		for _, row := range rows {
			if !seen[row.Service] {
				seen[row.Service] = true
				names = append(names, row.Service)
			}
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Fprintln(out, n)
		}
	default:
		items := make([]any, len(rows))
		for i, row := range rows {
			items[i] = row.view(o.NoTrunc)
		}
		return ui.Render(out, o.Format, items, []string{"NAME", "IMAGE", "COMMAND", "SERVICE", "CREATED", "STATUS", "PORTS"}, func(it any) []string {
			v := it.(PsView)
			return []string{v.Name, v.Image, v.Command, v.Service, v.RunningFor, v.Status, v.Ports}
		})
	}
	return nil
}

func quoteCommand(cmd string) string {
	if len(cmd) > 40 {
		cmd = cmd[:37] + "…"
	}
	return `"` + cmd + `"`
}

// findContainer returns the numbered replica of a service.
func (r *Runner) findContainer(ctx context.Context, service string, index int, all bool) (*engine.Container, error) {
	cs, err := r.containers(ctx, all)
	if err != nil {
		return nil, err
	}
	cs = serviceContainers(cs, []string{service}, false)
	if len(cs) == 0 {
		return nil, fmt.Errorf("service %q has no %scontainer", service, map[bool]string{true: "", false: "running "}[all])
	}
	if index <= 0 {
		return &cs[0], nil
	}
	for i := range cs {
		if containerNumber(cs[i]) == index {
			return &cs[i], nil
		}
	}
	return nil, fmt.Errorf("service %q has no container with index %d", service, index)
}
