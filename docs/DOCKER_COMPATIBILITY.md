# Docker Compose compatibility audit

Audited on 30 December 2026: apple-compose v0.7.2 (built from `bb5550b`) against Docker Compose v5.8.1, on Apple `container` 1.8.0.

**Verdict.** File parsing is close to identical, because both tools use compose-go. The gaps are in what happens after parsing: when containers are recreated, how volumes are filled, which exit codes come back, and attributes that are dropped without a warning. Several of these give a wrong result while reporting success.

**Update, 31 December 2026.** Every gap found has since been closed, apart from those the runtime itself imposes, which are listed under [What remains](#what-remains). Rows marked **Fixed** describe v0.7.2 as audited. Rows 1 to 7 were fixed in v0.8.0; the rest in v0.9.0.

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
| 6 | **Fixed.** `rm -f` | Skips running containers; `-f` only skips the prompt | Removes running containers. Without `-f` there is no prompt at all | live; prompt: code |
| 7 | **Fixed.** `config --no-interpolate` | Leaves `${SECRET}` as written | Flag is accepted and ignored, so resolved values are printed, secrets included | client |
| 8 | **Fixed.** `COMPOSE_PROFILES` in `.env`, or with spaces (`x, dbg`) | Honoured | Ignored, so profiled services are missing | client |
| 9 | **Fixed.** `COMPOSE_ENV_FILES` | Honoured | Ignored, so variables fall back to defaults | client |

## Medium: different behaviour

| # | Behaviour | Docker Compose | apple-compose | Checked |
| --- | --- | --- | --- | --- |
| 10 | **Fixed**; `delay` and `window` are warned about. `deploy.restart_policy` | Sets the restart policy | Dropped silently. The container stayed exited | live |
| 11 | **Fixed.** `restart SERVICE` | Restarts dependents only where `depends_on.restart: true` | Restarts every direct dependent | live |
| 12 | **Fixed.** `-t 0` on `stop` | Zero second timeout | Treated as unset, so the default or `stop_grace_period` applies. `down`, `restart` and `up` share the code | live |
| 13 | **Runtime limit.** The error now names the volume and the container holding it. `run` while the service is up and uses a named volume | Works | Fails with "storage device attachment is invalid", so `run --rm app migrate` style commands break | live |
| 14 | **Fixed**; `rm -v` too. `down -v` | Also removes anonymous volumes | Leaves them behind | live |
| 15 | **Fixed**, for networks created from now on. The containers on it are recreated too. Network definition changes, such as a new subnet | Recreates the network | Keeps the old network and says nothing | live |
| 16 | **Fixed.** Unused top-level networks and volumes | Left out unless `--all-resources` | Always created. Here `--all-resources` means "include services disabled by profiles" | dry-run |
| 17 | **Fixed.** `ps --format json` | One object per line, with `Publishers` | One indented array, no `Publishers`; `Ports` is a list, `Networks` and `Labels` are maps | live |
| 18 | **Fixed.** `ps --format '{{.Name}}'` and `table …` | Go templates | Ignored; prints the default table | live |
| 19 | **Fixed** where the runtime allows: in the foreground, and in the background with `tty: true`. In the background without a terminal it closes stdin, and a warning says so. `stdin_open` | Keeps stdin open | Dropped silently; `--interactive` is never passed | dry-run |
| 20 | **Fixed.** `attach: false` | Service is not attached by `up` | Ignored; its output is shown | live |
| 21 | **Runtime limit.** Service names over DNS | Embedded DNS server | Hosts file only. `getent` resolves a peer, `nslookup` returns NXDOMAIN, so software that queries DNS directly will not find peers | live |
| 22 | **Fixed.** `provider` services | Runs the provider | Tries to pull an image called `<project>-<service>` | dry-run |
| 23 | **Fixed** for Git, after a prompt that `--yes` skips. `oci://` is refused with an explanation. `include` from `oci://` | Fetched | Treated as a local path; fails. No remote loader is registered, so Git includes are not supported either (code) | client |
| 24 | **Fixed.** `HEALTHCHECK` defined in the image | Used | Only the Compose file's `healthcheck` is read, so `service_healthy` fails without one | code |
| 25 | **Fixed.** `pull_policy: daily`, `weekly`, `every_…` | Refreshes on schedule | Treated as `missing` | code |

## Service attributes

Each attribute was added on its own to a minimal service and dry-run.

**Mapped:** `cap_add`, `cap_drop`, `command`, `cpu_count`, `cpus`, `deploy.replicas`, `deploy.resources.limits.cpus` and `.memory`, `dns`, `dns_opt`, `dns_search`, `extra_hosts`, `init`, `labels`, `mac_address`, `mem_limit`, `network_mode: none`, network `aliases` and `internal`, `platform`, `ports`, `read_only`, `restart`, `shm_size`, `stop_grace_period`, `stop_signal`, `tmpfs`, `tty`, `ulimits`, `user`, `working_dir`. In `build`: `args`, `labels`, `no_cache`, `platforms`, `pull`, `secrets`, `tags`, `target`, and `ssh` for the default agent only.

Since the audit: `attach`, `deploy.restart_policy`, `post_start`, `pre_stop`, `provider`, `stdin_open` (row 19), the network driver option `com.docker.network.driver.mtu`, `build.dockerfile_inline` and Git build contexts.

**Warned about:** everything else. The list is in [unsupported.go](../internal/compose/unsupported.go), and a unit test fails when compose-go gains a service, build or network attribute that is neither handled nor reported. The one most likely to hurt is `ipv4_address`: services with hard-coded peer addresses start and then cannot reach each other.

**Refused with an error:** `network_mode: host`, ports with no published host port, `type: image` volumes, external secrets and configs, build contexts that are neither a directory nor a Git repository.

## Commands and flags

**Added since the audit:** the commands `attach`, `commit`, `export`, `scale`, `stats` and `volumes`; every flag the audit listed as missing or as doing nothing; and the environment variables `COMPOSE_ANSI`, `COMPOSE_COMPATIBILITY`, `COMPOSE_ENV_FILES`, `COMPOSE_IGNORE_ORPHANS`, `COMPOSE_PARALLEL_LIMIT`, `COMPOSE_PROGRESS`, `COMPOSE_REMOVE_ORPHANS` and `COMPOSE_STATUS_STDOUT`, from the environment or, except for `COMPOSE_ENV_FILES`, from `.env`.

**Accepted with a warning, because the runtime has no counterpart:** `build --builder`, `--provenance` and `--sbom`, `commit --author` and `--message`, `cp --archive`, and `cp --follow-link` out of a container.

**Refused:** `build --check` and `--print`, `build --ssh` with anything but the default agent, `commit --change`.

**Always fail:** `pause`, `unpause`, `events`. **Not implemented:** `bridge`, `publish`.

**Fixed since the audit:** `build --push` succeeded without pushing. `push` reported a refused push as `Pushed`, and also tried to push images the project does not build. `up` in the foreground ignored the limit in `restart: on-failure:N`. `up --attach` and `--no-attach` only changed the prefixes; the output was shown regardless.

## What matches

- `config` prints the same content as Docker for the same file, ignoring key order. This was compared for 19 combinations of its flags on one test project.
- Container, network and volume names, and the core `com.docker.compose.*` labels.
- `run` passes the command's exit code through.
- Peers resolve by service name through the system resolver.

## What remains

These come from the runtime and need a change there:

- No DNS server for service names (row 21), only the hosts file.
- No static addresses (`ipv4_address`, `ipv6_address`) and no host networking.
- A named volume attaches to one running container at a time (row 13). `x-apple-compose: {shared: true}` is the way round it.
- `attach` shows output only; nothing can be typed into a container that is already running.
- Healthchecks run only when a command asks, so there is no background health state.
- `up --timestamps` stamps lines with the time they were read.

`--resolve-image-digests` and `--lock-image-digests` use the digests of local images, because the runtime cannot ask a registry without pulling.

## Not covered

- The end-to-end suite passes on runtime 1.8.0. It covers inline Dockerfiles, image healthchecks, hooks, network replacement, `down -v`, `scale`, `cp`, `stats`, `commit` and `export`, but not filling volumes, `config --no-interpolate` or pushing.
- Git includes and build contexts were run from a public GitHub repository over HTTPS, by branch, commit and default branch, and `config` matched Docker's. SSH and private repositories are untested. Providers are tested only with a stand-in.
- Pushing was run against `ttl.sh` and a local `registry:2`; private registries that need a login are untested. The runtime uploads each platform's manifest under the image's own tag before the index replaces it, so a registry that drops replaced manifests, as `ttl.sh` does, ends up with an image nobody can pull. `registry:2` keeps them, and a round trip works.
- Ports published with no address are on IPv4 only, where Docker serves `::1` too. `APPLE_COMPOSE_IPV6_PORTS=on` publishes them on `[::]`, but the runtime then reaches containers over IPv6 only, so an app that listens on IPv4 alone stops answering.
- `--abort-on-container-exit` still returns 0 when the first container to exit was already running before `up`: the runtime gives no exit code for a container it was not attached to.
- `watch`, the `apple-docker` front end, multi-platform images and performance were not assessed.
