# Docker Compose compatibility audit

Audited on 30 December 2026: apple-compose v0.7.2 (built from `bb5550b`) against Docker Compose v5.8.1, on Apple `container` 1.8.0.

**Verdict.** File parsing is close to identical, because both tools use compose-go. The gaps are in what happens after parsing: when containers are recreated, how volumes are filled, which exit codes come back, and attributes that are dropped without a warning. Several of these give a wrong result while reporting success.

**Update, same day.** Rows 1 to 6 were fixed after the audit and are marked **Fixed**. The rows describe v0.7.2 as audited.

## How each claim was checked

| Tag | Meaning |
| --- | --- |
| live | Run on the real runtime in a throwaway project |
| dry-run | Read from the `container` commands `--dry-run` prints |
| client | Same input given to both CLIs, output compared |
| code | Read in this repository's source, not run |

Docker's side comes from its v5.8.1 source, client and documentation. The Docker daemon was not running, so no container was run under Docker for comparison.

## High: wrong result, no error

| # | Behaviour | Docker Compose | apple-compose | Checked |
| --- | --- | --- | --- | --- |
| 1 | **Fixed.** Image changes under the same tag | Recreates the container when the image digest differs | Keeps the old container and reports `Running`. Only the config hash is compared ([hash.go](../internal/compose/hash.go), [up.go](../internal/compose/up.go)), and the hash leaves out `build` | live, by retagging an image. `up --build` and `pull` then `up` take the same path (code) |
| 2 | **Fixed.** `up --abort-on-container-exit` | Returns the exit code of the first container to exit | Returns 0 unless `--exit-code-from` is given. A container that exited 3 gave 0, so a failing CI job passes | live |
| 3 | **Fixed**, by detaching; Docker also streams logs until ready. `up --wait` without `-d` | Returns once services are running or healthy | Reports `Healthy`, then stays attached until interrupted. The flag's help says it implies detached mode, but nothing sets it | live |
| 4 | **Fixed** for volumes `up`, `create` and `run` create, if the image has a shell. Docker also fills a volume that exists but is empty. New volume mounted over a directory the image fills | Copies the image's files into the volume | The volume is empty. Directories holding 17 and 90 entries in the image were empty when mounted. This breaks the common `/app/node_modules` pattern | live |
| 5 | **Fixed**, including `-V`. Anonymous volumes when a container is recreated | Carried over, unless `-V` is given | Replaced by a new empty volume. The old one is orphaned, not deleted | live |
| 6 | **Fixed**, except that there is still no prompt without `-f`. `rm -f` | Skips running containers; `-f` only skips the prompt | Removes running containers. Without `-f` there is no prompt at all | live; prompt: code |
| 7 | **Fixed.** `config --no-interpolate` | Leaves `${SECRET}` as written | Flag is accepted and ignored, so resolved values are printed, secrets included | client |
| 8 | `COMPOSE_PROFILES` in `.env`, or with spaces (`x, dbg`) | Honoured | Ignored, so profiled services are missing | client |
| 9 | `COMPOSE_ENV_FILES` | Honoured | Ignored, so variables fall back to defaults | client |

## Medium: different behaviour

| # | Behaviour | Docker Compose | apple-compose | Checked |
| --- | --- | --- | --- | --- |
| 10 | `deploy.restart_policy` | Sets the restart policy | Dropped silently. The container stayed exited | live |
| 11 | `restart SERVICE` | Restarts dependents only where `depends_on.restart: true` | Restarts every direct dependent | live |
| 12 | `-t 0` on `stop` | Zero second timeout | Treated as unset, so the default or `stop_grace_period` applies. `down`, `restart` and `up` share the code | live |
| 13 | `run` while the service is up and uses a named volume | Works | Fails with "storage device attachment is invalid", so `run --rm app migrate` style commands break | live |
| 14 | `down -v` | Also removes anonymous volumes | Leaves them behind | live |
| 15 | Network definition changes, such as a new subnet | Recreates the network | Keeps the old network and says nothing | live |
| 16 | Unused top-level networks and volumes | Left out unless `--all-resources` | Always created. Here `--all-resources` means "include services disabled by profiles" | dry-run |
| 17 | `ps --format json` | One object per line, with `Publishers` | One indented array, no `Publishers`; `Ports` is a list, `Networks` and `Labels` are maps | live |
| 18 | `ps --format '{{.Name}}'` and `table …` | Go templates | Ignored; prints the default table | live |
| 19 | `stdin_open` | Keeps stdin open | Dropped silently; `--interactive` is never passed | dry-run |
| 20 | `attach: false` | Service is not attached by `up` | Ignored; its output is shown | live |
| 21 | Service names over DNS | Embedded DNS server | Hosts file only. `getent` resolves a peer, `nslookup` returns NXDOMAIN, so software that queries DNS directly will not find peers | live |
| 22 | `provider` services | Runs the provider | Tries to pull an image called `<project>-<service>` | dry-run |
| 23 | `include` from `oci://` | Fetched | Treated as a local path; fails. No remote loader is registered, so Git includes are not supported either (code) | client |
| 24 | `HEALTHCHECK` defined in the image | Used | Only the Compose file's `healthcheck` is read, so `service_healthy` fails without one | code |
| 25 | `pull_policy: daily`, `weekly`, `every_…` | Refreshes on schedule | Treated as `missing` | code |

## Service attributes

Each attribute was added on its own to a minimal service and dry-run.

**Mapped:** `cap_add`, `cap_drop`, `command`, `cpu_count`, `cpus`, `deploy.replicas`, `deploy.resources.limits.cpus` and `.memory`, `dns`, `dns_opt`, `dns_search`, `extra_hosts`, `init`, `labels`, `mac_address`, `mem_limit`, `network_mode: none`, network `aliases` and `internal`, `platform`, `ports`, `read_only`, `restart`, `shm_size`, `stop_grace_period`, `stop_signal`, `tmpfs`, `tty`, `ulimits`, `user`, `working_dir`. In `build`: `args`, `labels`, `no_cache`, `platforms`, `pull`, `secrets`, `tags`, `target`, and `ssh` for the default agent only.

**Warned about:** `cgroup`, `cgroup_parent`, `cpuset`, `devices`, `domainname`, `gpus`, `group_add`, `hostname` (becomes a hosts alias), `ipc`, `memswap_limit`, `pid`, `pids_limit`, `post_start`, `pre_stop`, `privileged` (becomes all capabilities), `runtime`, `security_opt`, `sysctls`, `userns_mode`, unsupported network drivers and volume driver options. In `build`: `additional_contexts`, `cache_from`, `shm_size`.

**Refused with an error:** `network_mode: host`, ports with no published host port, `type: image` volumes, external secrets and configs, `build.dockerfile_inline`, remote build contexts.

**Dropped with no warning:**

- Resources: `blkio_config`, `cpu_percent`, `cpu_period`, `cpu_quota`, `cpu_rt_runtime`, `cpu_shares`, `mem_reservation`, `mem_swappiness`, `oom_kill_disable`, `oom_score_adj`, `deploy.resources.limits.pids`, `deploy.resources.reservations`
- Behaviour: `attach`, `deploy.restart_policy`, `logging`, `models`, `stdin_open`, `use_api_socket`
- Networking: `ipv4_address`, `link_local_ips`, `interface_name`, `gw_priority`, `driver_opts`, `enable_ipv6`, `attachable`, `ipam` gateway
- Storage: volume `subpath` and `driver`, bind `propagation` and `selinux`, `storage_opt`, secret `uid` and `mode`
- Build: `entitlements`, `extra_hosts`, `isolation`, `network`, `no_cache_filter`, `privileged`, `provenance`, `sbom`, `ulimits`
- Other: `annotations`, `credential_spec`, `device_cgroup_rules`, `external_links`, `isolation`, `uts`

`ipv4_address` is the one most likely to hurt: services with hard-coded peer addresses start normally and then cannot reach each other.

## Commands and flags

**Missing commands:** `attach`, `bridge`, `commit`, `export`, `publish`, `scale`, `stats`, `volumes`. Runtime 1.8.0 has its own `commit`, `export` and `stats`, so those three look achievable.

**Present but always fail:** `pause`, `unpause`, `events`.

**Missing flags:**

| Command | Flags |
| --- | --- |
| `up` | `--abort-on-container-failure`, `--menu`, `--quiet-build`, `--timestamps`, `--yes` |
| `run` | `--cap-add`, `--cap-drop`, `--env-from-file`, `--no-recreate`, `--no-tty`, `--quiet-build` |
| `exec` | `--no-tty` (`-T` works) |
| `create` | `--scale`, `--yes` |
| `start` | `--wait`, `--wait-timeout` |
| `build` | `--builder`, `--check`, `--memory`, `--print`, `--provenance`, `--sbom`, `--ssh` |
| `config` | `--environment`, `--lock-image-digests`, `--models`, `--no-env-resolution`, `--no-path-resolution`, `--resolve-image-digests`, `--variables` |
| `cp` | `--archive`, `--follow-link` |
| `ls` | `--filter` |
| `push` | `--ignore-missing` |

**Accepted but do nothing:** `config --no-normalize` and `--no-consistency`, `cp --all`, `kill --remove-orphans`, global `--compatibility`.

**Fixed since the audit:** `build --push` succeeded without pushing. `push` reported a refused push as `Pushed`, and also tried to push images the project does not build.

**Environment variables not read:** `COMPOSE_ANSI`, `COMPOSE_ENV_FILES`, `COMPOSE_IGNORE_ORPHANS`, `COMPOSE_PARALLEL_LIMIT`, `COMPOSE_PROGRESS`, `COMPOSE_REMOVE_ORPHANS`, `COMPOSE_STATUS_STDOUT` (code).

## What matches

- Resolved `config` for the `basic`, `fullstack` and `oneshot` examples is identical in content. `realworld` differs only in keeping an `env_file` key that Docker drops.
- Container, network and volume names, and the core `com.docker.compose.*` labels.
- `run` passes the command's exit code through.
- Peers resolve by service name through the system resolver.

## README statements to correct

- `stdin_open` is listed as supported. It has no effect.
- `logging` is listed as ignored with a warning. There is no warning.
- `commit` is listed as something the runtime cannot do. Runtime 1.8.0 has `container commit`.

## Suggested order of work

1. **Small fixes (8, 9, 10, 11, 12, 19).** Each looks like a change to a few lines.
2. **`down -v` (14).** The runtime records which volumes a container mounts, so `down -v` can find the anonymous ones.
3. **Warn on everything dropped.** Compare the parsed service with a list of handled attributes, so new Compose attributes warn by default.
4. **`ps` output (17, 18).** Match Docker's JSON lines and templates.

Rows 13 and 21, static addresses and host networking come from the runtime. They need a workaround or clear documentation rather than a simple fix.

## Not covered

- The end-to-end suite was not part of the audit. It has since passed on runtime 1.8.0 with the fixes above, but has no tests for filling volumes, `config --no-interpolate` or pushing. A push to a real registry is untested.
- `--abort-on-container-exit` still returns 0 when the first container to exit was already running before `up`: the runtime gives no exit code for a container it was not attached to.
- `watch`, the `apple-docker` front end, multi-platform images and performance were not assessed.
