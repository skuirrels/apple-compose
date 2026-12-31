# apple-compose

`docker compose` and a `docker` command line for [Apple's `container` runtime](https://github.com/apple/container) on macOS.

Two binaries ship together: `apple-compose`, the Compose implementation, and `apple-docker`, a Docker CLI front end that translates `docker run`, `ps`, `build`, `network`, `volume` and the rest onto the runtime, so `alias docker=apple-docker` keeps scripts and habits working.

apple-compose reads standard Compose files (`compose.yaml`, `docker-compose.yml`, overrides, `.env`, profiles, `extends`, `include`) and runs them on Apple's native, VM-isolated Linux containers. It keeps Docker Compose's command names, flags, container names and labels, so existing projects and muscle memory carry over.

```console
$ apple-compose up -d
 ✔ Network shop_default        Created
 ✔ Volume shop_pgdata          Created
 ✔ Container shop-db-1         Started
 ⠿ Waiting for shop-db-1 to be healthy
 ✔ Container shop-db-1         Healthy
 ✔ Container shop-api-1        Started
 ✔ Container shop-web-1        Started
$ apple-compose ps
NAME         IMAGE            COMMAND                 SERVICE   CREATED          STATUS          PORTS
shop-api-1   shop-api         "node server.js"        api       12 seconds ago   Up 10 seconds   0.0.0.0:3000->3000/tcp
shop-db-1    postgres:16      "docker-entrypoint.s…"  db        14 seconds ago   Up 13 seconds
shop-web-1   nginx:alpine     "nginx -g daemon off;"  web       11 seconds ago   Up 9 seconds    0.0.0.0:8080->80/tcp
```

## Requirements

- Apple silicon Mac running **macOS 26** or later (the runtime's custom networks need it).
- [Apple `container`](https://github.com/apple/container/releases) 1.3 or later, with its services started (`container system start`). Tested against 1.3.1, 1.4.1, 1.6.1, 1.7.1 and 1.8.0. From 1.8.0 the runtime filters container listings by label itself; earlier versions list every container and apple-compose filters them.

macOS asks once whether the runtime's helper (`container-runtime-linux`) may use the local network. Published ports stay unreachable until that is allowed under System Settings › Privacy & Security › Local Network.

## Install

### Homebrew

The formula is served from this repository as a tap while the project is being tested. homebrew-core requires a project to be notable (roughly 75 stars, 30 forks or 30 watchers) before accepting a formula, so submission waits until the repository qualifies.

```bash
brew tap skuirrels/apple-compose https://github.com/skuirrels/apple-compose
brew trust skuirrels/apple-compose   # Homebrew 6 refuses third-party taps until trusted
brew install skuirrels/apple-compose/apple-compose
```

Upgrade later with `brew upgrade apple-compose`.

### Direct from GitHub

Each [release](https://github.com/skuirrels/apple-compose/releases) ships a `darwin_arm64` archive and a `checksums.txt`. Pick a version, verify it, and place the binary on your `PATH`:

```bash
VERSION=0.9.0
curl -fsSLO "https://github.com/skuirrels/apple-compose/releases/download/v${VERSION}/apple-compose_${VERSION}_darwin_arm64.tar.gz"
curl -fsSLO "https://github.com/skuirrels/apple-compose/releases/download/v${VERSION}/checksums.txt"
grep "apple-compose_${VERSION}_darwin_arm64.tar.gz" checksums.txt | shasum -a 256 -c -
tar -xzf "apple-compose_${VERSION}_darwin_arm64.tar.gz" apple-compose apple-docker
sudo install -m 0755 apple-compose apple-docker /usr/local/bin/
```

If you downloaded the archive with a browser rather than `curl`, macOS quarantines it; clear that before running:

```bash
xattr -d com.apple.quarantine /usr/local/bin/apple-compose /usr/local/bin/apple-docker
```

Release binaries carry Go's ad-hoc signature but are not notarised: that needs an Apple Developer Program membership, which this project does not have. Neither install path above trips Gatekeeper: Homebrew compiles from source on your machine, and `curl` downloads carry no quarantine attribute. The `xattr` step is only for archives fetched with a browser. The release workflow is ready to sign and notarise should Developer ID secrets ever be added.

### From source

Requires Go 1.27 or later:

```bash
go install github.com/skuirrels/apple-compose/cmd/apple-compose@latest
```

or clone the repository and run `make build`, which produces `bin/apple-compose`.

Whichever route you take, confirm the binary sees the runtime:

```bash
apple-compose version
```

### Use it as `container compose`

The `container` CLI discovers plugins, so apple-compose can install itself as a subcommand:

```bash
apple-compose plugin install
container compose up -d
```

When the runtime is installed system-wide under `/usr/local`, the plugin directory is root-owned, so run `sudo apple-compose plugin install` once.

### Use it as `docker`

`apple-docker` speaks Docker's CLI. Alias it, or symlink it as `docker`, and existing scripts run unchanged:

```bash
alias docker=apple-docker
docker run -d --name web -p 8080:80 nginx:alpine
docker ps --format '{{.Names}} {{.Status}}'
docker exec -it web sh
docker compose up -d
```

## Usage

The command surface mirrors Docker Compose. Global options go before the subcommand, exactly as with `docker compose`:

```bash
apple-compose -f compose.yaml -f compose.override.yaml -p myproject --profile debug up -d
```

| Command | Notes |
| --- | --- |
| `up`, `down`, `start`, `stop`, `restart`, `kill`, `rm`, `create` | Dependency ordering, `depends_on` conditions (`service_started`, `service_healthy`, `service_completed_successfully`), `--wait`, `--scale`, `--remove-orphans`, `--force-recreate`, `--exit-code-from`, `--abort-on-container-exit`, `--abort-on-container-failure`, `--attach-dependencies`, `--no-deps`, `--build`, `--pull`. Services whose configuration hash or image digest changed are recreated, unchanged ones are left alone. A network whose definition changed is replaced, along with the containers on it. `down -v` and `rm -v` also remove anonymous volumes. `rm` asks first unless `-f` is given. |
| `scale`, `attach`, `commit`, `export` | `attach` shows output only: the runtime cannot send input to a running container. |
| `ps`, `ls`, `images`, `volumes`, `port`, `top`, `stats`, `logs` | `ps --format json` (one object per line, as Docker prints it), `ps --format '{{.Name}} {{.State}}'`, `ps --health` (probes healthchecks on demand; formats with a health field do so by themselves), `logs -f --tail --since --until -t`. |
| `exec`, `run`, `cp`, `wait` | `run --rm` one-off containers with dependencies started first. |
| `pull`, `push`, `build` | `build` uses the runtime's BuildKit builder with `args`, `target`, `platforms`, `secrets`, `ssh`, `labels`, `no_cache`, `pull`. `push` and `build --push` push the services that have both `build` and `image`, including `build.tags`. |
| `config` | Renders the resolved project (`--services`, `--images`, `--hash`, `--variables`, `--environment`, `--format json`). `--no-interpolate` leaves `${VAR}` as written. Networks and volumes no service uses are left out, here and in `up`, unless the global `--all-resources` is given. |
| `version`, `plugin` | `plugin install` registers `container compose`. |

Add `--dry-run` to any command to print the `container` invocations without running them, and `--debug` to echo them as they run.

## How it maps Compose onto the runtime

Apple's runtime runs each container in its own lightweight VM and exposes a CLI with JSON output. apple-compose drives that CLI; it keeps no state of its own beyond generated hosts files. The runtime is always the source of truth, so `container ls` shows exactly what apple-compose created, labelled with the usual `com.docker.compose.*` labels.

### Service discovery

The runtime cannot resolve bare container names on custom networks ([apple/container#1809](https://github.com/apple/container/issues/1809)). Runtime 1.6 added DNS aliases for a network attachment, but macOS resolves those through its own resolver files rather than containers resolving them between themselves, and the request above is still open: on 1.6.1, two containers sharing a custom network resolve neither each other's names nor an alias. apple-compose therefore bind-mounts a generated hosts file over `/etc/hosts` in every service container and rewrites it as peers start. Names resolve without a shell in the image, without DNS setup, and immediately after a peer is (re)created:

- every service name, container name, `container_name`, `hostname` and network alias of peers on a shared network;
- `extra_hosts`, including `host-gateway`;
- `host.docker.internal`, `gateway.docker.internal` and `host.containers.internal` for the Mac itself.

Disable it per service with `x-apple-compose: {hosts_file: false}`.

Containers `apple-docker run` creates on a user-defined network get the same treatment, and compose services and plain `docker run` containers resolve one another when they share a network, as they do on Docker.

### Supported Compose attributes

`image`, `build`, `command`, `entrypoint`, `environment`, `env_file`, `working_dir`, `user`, `ports` (including ranges), `expose`, `volumes` (bind, named, anonymous, tmpfs, read-only), `tmpfs`, `networks` (several per service, aliases, `mac_address`), `network_mode: none`, `dns`, `dns_search`, `dns_opt`, `extra_hosts`, `links`, `depends_on`, `healthcheck`, `labels`, `container_name`, `scale` and `deploy.replicas`, `cpus` and `deploy.resources.limits.cpus` (rounded up to whole CPUs), `mem_limit` and `deploy.resources.limits.memory`, `shm_size`, `ulimits`, `cap_add`, `cap_drop`, `read_only`, `init`, `platform`, `stop_signal`, `stop_grace_period`, `tty`, `stdin_open`, `attach`, `restart` and `deploy.restart_policy`, `post_start`, `pre_stop`, `provider`, `profiles`, `pull_policy` (including `daily`, `weekly` and `every_…`), `secrets` and `configs` (file, environment and inline content, mounted read-only), `extends`, `include` (local files and Git repositories), `develop.watch`, `x-*` extensions.

### Published ports on IPv6

A port that names no address is published on IPv4, so `localhost` and `127.0.0.1` reach it, but a client that only tries `::1` does not. Browsers and `curl` fall back to IPv4 by themselves.

Set `APPLE_COMPOSE_IPV6_PORTS=on` to publish such ports on `[::]` instead, which serves clients on both. Use it only when every app listens on IPv6 too: the runtime then connects to the container over IPv6 whichever way the client came in, so an app listening on `0.0.0.0` alone, as Flask does, resets every connection. The runtime refuses the same port on both addresses, so there is no setting that suits every app. On a host without IPv6 the variable has no effect.

A port bound to a specific address, such as `127.0.0.1:8080:80`, is passed through untouched. `apple-docker run -p` follows the same rules.

### Watch mode

`apple-compose watch` and `up --watch` apply a service's `develop.watch` triggers as files change: `sync` copies changed files into the container, `rebuild` rebuilds the image and recreates the service, `restart` and `sync+restart` restart it, and `sync+exec` runs a command afterwards. `ignore` and `include` patterns match a whole relative path when they contain a slash and any single path segment otherwise, so `node_modules` excludes it at any depth; `.git` is always excluded. `--prune` also deletes files inside the container when they disappear from the host.

Changes are found by rescanning the watched trees every 500 ms, tunable with `--interval`. Polling costs a directory walk rather than a file descriptor per file, which is what macOS charges for a kqueue watch on a large source tree. `up --watch` runs the services in the background and watches in the foreground; stopping the watch leaves them running, as Compose does.

### Where the runtime differs from Docker

| Compose feature | Behaviour on Apple's runtime |
| --- | --- |
| `restart` | The runtime has no restart policies, so apple-compose supervises them. `up` in the foreground restarts exited services itself; `up -d` and `start` launch a per-project background supervisor that restarts them, honours `on-failure[:N]`, and leaves containers stopped by `stop`, `kill`, or `down` alone. The first exit of a detached container has no known exit code and counts as a failure; later exits are exact. The supervisor logs to `~/Library/Application Support/apple-compose/projects/<project>/supervisor.log` and exits when nothing is left to restart; `ps` shows `Up 5 seconds (restarted 2)` for containers it has restarted. |
| `healthcheck` | No daemon runs checks continuously. apple-compose probes during `up` (for `depends_on` and `--wait`) and on `ps --health`. The image's own `HEALTHCHECK` is used where the service defines none. |
| `stdin_open` | Works in the foreground, and in the background with `tty: true`. The runtime closes the stdin of a background container without a terminal; a warning says so. |
| Static addresses (`ipv4_address`) | The runtime assigns addresses itself; ignored with a warning. Use service names. |
| New volumes | Runtime volumes are ext4 disk images that start with a `lost+found` directory. apple-compose removes it from a volume it creates, named or anonymous, and copies in the files and ownership the image has at the mount point, as Docker does, unless `volume.nocopy` is set. This starts a short-lived helper container from the image, which needs a shell; without one the files are not copied and a warning says so. A volume that already exists is left as it is, even when empty. |
| Named volumes shared by several services | A named volume is a disk image attached to one running container at a time. Use a bind mount, Docker's `driver_opts: {type: none, o: bind, device: ./path}`, or `x-apple-compose: {shared: true}` on the volume to back it with a host directory. `run` on a service whose volume is in use fails for the same reason and names the container. |
| `hostname` | The runtime derives the hostname from the container name; the requested hostname becomes a hosts-file alias. |
| Ephemeral host ports (`ports: ["80"]`) | The runtime cannot allocate host ports; set a published port. A host range with one container port (`"8000-8010:80"`) publishes the first free port in the range, as Docker does. |
| `network_mode: host`, `service:`, `container:` | Not possible for VM-isolated containers; an error is raised. |
| `privileged` | Mapped to `cap_add: [ALL]` inside the VM. |
| `devices`, `sysctls`, `security_opt`, `pid`, `ipc`, `userns_mode`, `cgroup*`, `group_add`, `volumes_from`, `gpus`, `pids_limit`, `cpuset`, `logging` and [others](docs/DOCKER_COMPATIBILITY.md#service-attributes) | Ignored with a warning. |
| `cp` with a bind-mounted path | The runtime copies from the container's root filesystem only. |
| `pause`, `unpause`, `events` | Not supported by the runtime. |
| `logs --since/--until/--timestamps` | The runtime stores lines without times. `--timestamps` stamps each line with the time it was read; `--since`/`--until` include a container's stored output when it started inside the window and filter live output line by line. |

### The `x-apple-compose` extension

```yaml
services:
  api:
    image: ghcr.io/example/api
    x-apple-compose:
      args: ["--ssh"]          # extra `container create` arguments, verbatim
      hosts_file: true          # generated /etc/hosts (default true)
      rosetta: false            # force Rosetta translation on
      virtualization: false     # expose nested virtualisation
      kernel: /path/to/vmlinux  # custom guest kernel
volumes:
  assets:
    x-apple-compose:
      shared: true              # host-directory backed, mountable by several services
```

## The Docker CLI front end

`apple-docker` accepts Docker's commands, flags and `--format` templates and translates them onto the `container` CLI. Attached commands (`run`, `exec`, `logs -f`, `build`, `pull`, `push`, `start -a`) hand the terminal straight to the runtime, so TTYs, signals and exit codes behave as with Docker. The exception is a container that needs a generated hosts file, which is created and started in two steps so its neighbours learn its address. Listing commands read the runtime's JSON and print Docker's tables, `--format json`, and Go templates such as `{{.Names}}` or `{{.State.Status}}`.

| Command group | Supported | Notes |
| --- | --- | --- |
| `run`, `create` | `-d`, `--rm`, `-it`, `--name`, `-p`, `-v`, `--mount`, `--tmpfs`, `-e`, `--env-file`, `-w`, `-u`, `-l`, `--network`, `--network-alias`, `--add-host`, `--dns*`, `--entrypoint`, `--platform`, `--cpus`, `-m`, `--cap-add/drop`, `--privileged`, `--read-only`, `--init`, `--shm-size`, `--ulimit`, `--cidfile`, `--pull`, `--restart` | a container on a user-defined network, or one given `--add-host`, gets a generated `/etc/hosts` so it resolves its neighbours by name and alias, which also means it is started in two steps rather than by handing the terminal straight to the runtime; `--cpus` rounds up to whole CPUs; `--network host`, `-p 80` without a host port, and `--publish-all` are refused; `--restart` on a detached container is honoured by apple-compose's supervisor (the containers form the pseudo project `apple-docker`); `--hostname` warns; cgroup, device, healthcheck and logging flags are accepted and ignored with a warning. |
| `ps`, `container ls` | `-a`, `-q`, `-n`, `-l`, `--no-trunc`, `--filter name/id/status/label/ancestor/network/volume`, `--format table/json/template` | `--size` is unavailable. |
| `start`, `stop`, `restart`, `kill`, `rm`, `wait`, `port`, `top`, `cp`, `commit`, `export`, `stats`, `logs`, `exec`, `attach` | Docker's flags | `wait` prints 0 because the runtime reports no exit code for detached containers; `attach` works only on stopped containers; `logs --since/--until` are ignored; `cp` writes into the container's own filesystem, so a destination under a volume or bind mount is written beneath the mount and never appears. Copy to a path such as `/tmp` and move the file inside the container. |
| `inspect` | containers, images, networks, volumes; `--format`, `--type` | Docker-shaped JSON (`.State`, `.Config`, `.NetworkSettings`, `.Mounts`, `.HostConfig`) with the runtime's full record under `.Runtime`. |
| `images`, `pull`, `push`, `tag`, `rmi`, `build`, `image ls/rm/inspect/prune/save/load` | Docker's flags; `--filter reference=`, `--digests`, `--format` | `build --push` pushes every `--tag` once the build succeeds. `build -q` uses plain progress because the runtime's quiet mode hangs, still so on 1.6.1; `build --check`, `history` and `import` are unavailable. |
| `network ls/create/rm/inspect/prune` | `--subnet`, `--internal`, `--label`, `-o`, filters, `--format` | `connect`/`disconnect` are impossible: the runtime attaches networks at create time. |
| `volume ls/create/rm/inspect/prune` | `--label`, `--opt` (`size=` maps to the runtime's size), filters, `--format` | `prune` keeps unused named volumes unless `-a` is given, as in Docker; the runtime's own `container volume prune` removes them, through 1.8.0. |
| `system df/prune/info`, `info`, `version`, `login`, `logout` | | `prune` asks for confirmation like Docker, and `--volumes` removes only anonymous volumes; `login -p` feeds the runtime's stdin. |
| `container clean`, `system clean` | apple-docker extension | Runs the runtime's `clean` (1.4 or later), which trims unused blocks from container disks to give space back to the host. |
| `compose` | everything apple-compose does | Runs in-process. |
| `pause`, `unpause`, `rename`, `diff`, `events`, `update` | ❌ | Each explains why the runtime cannot do it. |

Global Docker flags (`-H`, `--context`, `--config`, `-l`, `--tls*`) are accepted and ignored. `--dry-run` prints the translated `container` command instead of running it.

## Environment variables

| Variable | Effect |
| --- | --- |
| `APPLE_COMPOSE_DNS` | Comma-separated nameservers for every container and image build that sets none of its own. Unset, apple-compose first asks the runtime whether it has nameservers of its own, under `[container.dns]` in `~/.config/container/config.toml`, and leaves them alone if so. Otherwise it probes the resolver the runtime puts on each network's gateway and, only when that is silent, supplies the Mac's own nameservers, or `1.1.1.1` and `8.8.8.8` when those are loopback proxies a container cannot reach. `runtime` keeps the runtime's resolver unconditionally. |
| `APPLE_COMPOSE_MEMORY` | Memory size, for example `4g`, for every container that sets no limit of its own. Unset, containers get half the Mac's memory with a 2 GB floor, since Docker imposes no limit and the runtime's 1 GB stops images such as SQL Server. A VM's memory is only committed as the guest uses it. `runtime` passes no flag. |
| `APPLE_COMPOSE_CPUS` | CPU count for every container that sets no limit of its own. Unset, containers may use every CPU, as with Docker. `runtime` keeps the runtime's four. |
| `APPLE_COMPOSE_IPV6_PORTS` | Set to `on` to publish ports on IPv6 as well as IPv4. Off by default. See [Published ports on IPv6](#published-ports-on-ipv6). |
| `CONTAINER_BIN` | Path to the `container` executable when it is not on `PATH`. |
| `APPLE_COMPOSE_HOME` | State directory (default `~/Library/Application Support/apple-compose`). |
| `COMPOSE_FILE`, `COMPOSE_PROJECT_NAME`, `COMPOSE_PROFILES`, `COMPOSE_PATH_SEPARATOR`, `COMPOSE_ENV_FILES`, `COMPOSE_ANSI`, `COMPOSE_PROGRESS`, `COMPOSE_PARALLEL_LIMIT`, `COMPOSE_REMOVE_ORPHANS`, `COMPOSE_IGNORE_ORPHANS`, `COMPOSE_COMPATIBILITY`, `COMPOSE_STATUS_STDOUT` | Honoured as by Docker Compose, from the environment or `.env` (`COMPOSE_ENV_FILES` from the environment only). |

## Development

```bash
make build      # bin/apple-compose
make test       # unit tests
make cover      # unit tests with a coverage summary (coverage.out)
make e2e        # end-to-end tests against a running container runtime
```

Unit tests drive the orchestration code against a fake `container` executable (`internal/enginetest`), so they need no runtime; they cover `up` planning, recreation, scaling, dependency conditions, the restart supervisor, and every lifecycle command. `make e2e` boots real containers.

How it compares with Docker Compose itself is audited in [docs/DOCKER_COMPATIBILITY.md](docs/DOCKER_COMPATIBILITY.md). A feature matrix against the other compose tools for this runtime is in [docs/COMPARISON.md](docs/COMPARISON.md). Decisions taken while charting the project live in `.scratch/apple-compose/`.

## Licence

Apache-2.0.
