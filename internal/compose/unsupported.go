package compose

import (
	"maps"
	"slices"

	"github.com/compose-spec/compose-go/v2/types"
)

// optMTU is the network driver option for the packet size, the one driver
// option the runtime has a counterpart for.
const optMTU = "com.docker.network.driver.mtu"

// attrs collects the names of attributes that are set.
type attrs []string

func (a *attrs) add(set bool, name string) {
	if set && !slices.Contains(*a, name) {
		*a = append(*a, name)
	}
}

// droppedAttributes lists the service attributes that are set and that
// nothing here maps, beyond those warnUnsupported words individually. They
// are reported rather than lost: a limit or address that quietly does not
// apply is worse than one refused.
func droppedAttributes(s types.ServiceConfig) []string {
	var a attrs
	a.add(s.BlkioConfig != nil, "blkio_config")
	a.add(s.CPUPercent != 0, "cpu_percent")
	a.add(s.CPUPeriod != 0, "cpu_period")
	a.add(s.CPUQuota != 0, "cpu_quota")
	a.add(s.CPURTPeriod != 0, "cpu_rt_period")
	a.add(s.CPURTRuntime != 0, "cpu_rt_runtime")
	a.add(s.CPUShares != 0, "cpu_shares")
	a.add(s.MemReservation != 0, "mem_reservation")
	a.add(s.MemSwappiness != 0, "mem_swappiness")
	a.add(s.OomKillDisable, "oom_kill_disable")
	a.add(s.OomScoreAdj != 0, "oom_score_adj")
	a.add(len(s.StorageOpt) > 0, "storage_opt")
	a.add(s.Logging != nil || s.LogDriver != "" || len(s.LogOpt) > 0, "logging")
	a.add(len(s.Models) > 0, "models")
	a.add(s.UseAPISocket, "use_api_socket")
	a.add(len(s.Annotations) > 0, "annotations")
	a.add(s.CredentialSpec != nil, "credential_spec")
	a.add(len(s.DeviceCgroupRules) > 0, "device_cgroup_rules")
	a.add(len(s.ExternalLinks) > 0, "external_links")
	a.add(s.Isolation != "", "isolation")
	a.add(s.Uts != "", "uts")
	a.add(s.VolumeDriver != "", "volume_driver")
	a.add(len(s.PreStart) > 0, "pre_start")
	if d := s.Deploy; d != nil {
		if l := d.Resources.Limits; l != nil {
			a.add(l.Pids != 0, "deploy.resources.limits.pids")
			a.add(len(l.Devices)+len(l.GenericResources) > 0, "deploy.resources.limits.devices")
		}
		a.add(d.Resources.Reservations != nil, "deploy.resources.reservations")
		if p := d.RestartPolicy; p != nil {
			a.add(p.Delay != nil, "deploy.restart_policy.delay")
			a.add(p.Window != nil, "deploy.restart_policy.window")
			a.add(p.MaxAttempts != nil && p.Condition != "on-failure", "deploy.restart_policy.max_attempts")
		}
	}
	for _, key := range slices.Sorted(maps.Keys(s.Networks)) {
		n := s.Networks[key]
		if n == nil {
			continue
		}
		a.add(n.Ipv4Address != "", "ipv4_address")
		a.add(n.Ipv6Address != "", "ipv6_address")
		a.add(len(n.LinkLocalIPs) > 0, "link_local_ips")
		a.add(n.InterfaceName != "", "interface_name")
		a.add(n.GatewayPriority != 0, "gw_priority")
		a.add(len(n.DriverOpts) > 0, "networks.driver_opts")
	}
	for _, v := range s.Volumes {
		if v.Volume != nil {
			a.add(v.Volume.Subpath != "", "volumes.volume.subpath")
			a.add(len(v.Volume.Labels) > 0, "volumes.volume.labels")
		}
		if v.Bind != nil {
			a.add(v.Bind.Propagation != "", "volumes.bind.propagation")
			a.add(v.Bind.SELinux != "", "volumes.bind.selinux")
			a.add(v.Bind.Recursive != "", "volumes.bind.recursive")
		}
	}
	for _, ref := range s.Secrets {
		a.add(ref.UID != "" || ref.GID != "" || ref.Mode != nil, "secrets uid, gid and mode")
	}
	for _, ref := range s.Configs {
		a.add(ref.UID != "" || ref.GID != "" || ref.Mode != nil, "configs uid, gid and mode")
	}
	return a
}

// droppedBuildAttributes is droppedAttributes for a build section.
func droppedBuildAttributes(b *types.BuildConfig) []string {
	var a attrs
	a.add(len(b.Entitlements) > 0, "build.entitlements")
	a.add(len(b.ExtraHosts) > 0, "build.extra_hosts")
	a.add(b.Isolation != "", "build.isolation")
	a.add(b.Network != "", "build.network")
	a.add(len(b.NoCacheFilter) > 0, "build.no_cache_filter")
	a.add(b.Privileged, "build.privileged")
	a.add(b.Provenance != "" && b.Provenance != "false", "build.provenance")
	a.add(b.SBOM != "" && b.SBOM != "false", "build.sbom")
	a.add(len(b.Ulimits) > 0, "build.ulimits")
	for _, k := range b.SSH {
		a.add(k.ID != "default" || k.Path != "", "build.ssh keys other than the default agent")
	}
	return a
}

// droppedNetworkAttributes is droppedAttributes for a top-level network.
func droppedNetworkAttributes(n types.NetworkConfig) []string {
	var a attrs
	for _, k := range slices.Sorted(maps.Keys(n.DriverOpts)) {
		a.add(k != optMTU, "driver_opts."+k)
	}
	a.add(n.Attachable, "attachable")
	a.add(n.EnableIPv4 != nil && !*n.EnableIPv4, "enable_ipv4: false")
	// Runtime networks always have an IPv6 prefix, so only refusing it fails.
	a.add(n.EnableIPv6 != nil && !*n.EnableIPv6, "enable_ipv6: false")
	a.add(n.Ipam.Driver != "" && n.Ipam.Driver != "default", "ipam.driver")
	a.add(len(n.Ipam.Options) > 0, "ipam.options")
	for _, p := range n.Ipam.Config {
		if p == nil {
			continue
		}
		a.add(p.Gateway != "", "ipam.config.gateway")
		a.add(p.IPRange != "", "ipam.config.ip_range")
		a.add(len(p.AuxiliaryAddresses) > 0, "ipam.config.aux_addresses")
	}
	return a
}
