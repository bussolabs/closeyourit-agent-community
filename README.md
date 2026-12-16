# closeyourit-agent

Server monitoring agent for [CloseYourIt](https://closeyour.it), the open source tracker for errors,
logs, uptime and servers. Every 60 seconds it collects CPU, memory, disks (I/O and SMART), network,
sensors, GPUs, Docker/Podman containers, systemd services, journald errors and PostgreSQL health,
and pushes them as JSON to `POST /api/v1/servers/samples` of your CloseYourIt.

Collection is derived from the [Beszel](https://github.com/henrygd/beszel) agent (MIT, see
`NOTICE.md`); the transport is a plain HTTPS push with a bearer token.

## Install

Copy the agent token from **Monitor › Servers › Agent tokens** in your CloseYourIt, then pick one:

- **Docker**: `examples/docker-compose.yml` (image `ghcr.io/bussolabs/closeyourit-agent`). The
  agent runs as the unprivileged user `closeyourit` (uid/gid `10001`): on start the entrypoint hands
  it the data volume (volumes written by older images belong to root) and, when one is mounted, the
  Docker socket, then drops root. A socket owned by group `0` is never granted (the agent would get
  every file the root group can read): the agent starts without containers and its log says so. The
  example does not give the agent the socket: it reaches Docker
  through `tecnativa/docker-socket-proxy`, pinned by digest and published on `127.0.0.1:2375` only,
  which lets through the reads the monitoring needs (`CONTAINERS=1`, `INFO=1`) and refuses every
  write (`POST=0`). Without root, `smartctl` cannot read the disks inside the container: use the
  systemd install for SMART, or add the devices and `cap_add: [SYS_RAWIO]` to the service yourself.
  The data folder is declared (`CYI_AGENT_DATA_DIR`): if it is not writable the agent stops with a
  clear error instead of writing to a folder that disappears with the container.
- **Without Docker**: the binary from the [latest release](../../releases/latest) plus
  `examples/closeyourit-agent.service` and its limits
  `examples/closeyourit-agent.service.d/hardening.conf`, copied into
  `/etc/systemd/system/closeyourit-agent.service.d/`. The file explains which limits are applied
  and why the others are left out: the agent runs the package updates you ask for from the panel,
  and every limit of the service applies to them too.

## Verify a release

Every release signs `checksums.txt` with cosign keyless signing (Sigstore): the signature is bound
to the `release.yml` workflow of this repository and to the release tag, and no key is kept anywhere.
The bundle `checksums.txt.sigstore.json` is published next to it. To verify version `X.Y.Z`
(cosign 2.4 or later):

```bash
gh release download vX.Y.Z --repo bussolabs/closeyourit-agent-community \
  --pattern 'closeyourit-agent_linux_amd64.tar.gz' --pattern 'checksums.txt*'
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity https://github.com/bussolabs/closeyourit-agent-community/.github/workflows/release.yml@refs/tags/vX.Y.Z \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
sha256sum --check --ignore-missing checksums.txt   # macOS: shasum -a 256 -c --ignore-missing checksums.txt
```

`script/verify-release.sh <dir> <archive> X.Y.Z bussolabs/closeyourit-agent-community` runs the same
two checks and stops with the reason when either fails.

## Configuration

| Variable | Meaning |
|---|---|
| `CYI_ENDPOINT` | Base URL of your CloseYourIt, for example `https://closeyourit.example.com`. Required. |
| `CYI_TOKEN` | Enrollment token `cyi_s_…`. Required (or `CYI_TOKEN_FILE`). |
| `CYI_INTERVAL` | Push interval, default `60s`. |
| `CYI_HOST_NAME` | Overrides the reported host name. |
| `LOG_LEVEL` | `debug`, `info`, `warn` or `error`. |

Collector settings take the `CYI_AGENT_` prefix (for example `CYI_AGENT_GPU_COLLECTOR`); the
`BESZEL_AGENT_` prefix still works as a deprecated alias. Keys: `GPU_COLLECTOR`,
`EXCLUDE_CONTAINERS`, `DOCKER_HOST`, `EXTRA_FILESYSTEMS`, `SENSORS`, `PRIMARY_SENSOR`,
`SMART_INTERVAL`, `SMART_DEVICES`, `EXCLUDE_SMART`, `MEM_CALC`, `DISK_USAGE_CACHE`, `SKIP_GPU`.

- **Journald**: `SKIP_JOURNAL=true` turns it off; `JOURNAL_PRIORITY` (default `3`) and
  `JOURNAL_TAIL` (default `50`).
- **PostgreSQL**: `CYI_AGENT_DB_ENABLE` (`auto`, `true`, `false`), `CYI_AGENT_DB_SOCKET`,
  `CYI_AGENT_DB_USER`, `CYI_AGENT_DB_DBNAME`, `CYI_AGENT_DB_TOP_TABLES`; the standard libpq
  variables work too.

## Actions

After the first push the agent keeps a per-host credential in
`/var/lib/closeyourit-agent/credentials.json` (mode 0600). It only runs allow-listed actions
requested from CloseYourIt, never arbitrary commands:

| Action | Command |
|---|---|
| `apply_security_updates` | `unattended-upgrade --verbose` |
| `apply_all_updates` | `apt-get -y upgrade` (non-interactive, English locale, keeps existing config files) |
| `reboot` | `systemctl reboot` |

`apply_all_updates` does not refresh the package lists first. When the upgrade fails because a
package could not be downloaded (exit code 100 with `Failed to fetch` or `Unable to fetch some
archives`), the agent runs `apt-get update` once and retries the upgrade once. If the refresh fails,
times out or leaves some index files not downloaded, the action stops without retrying. A failed
`apply_all_updates` reports how the command ended and the last lines of apt's output, up to 2000
characters.

## Development

```bash
mise install   # Go version pinned in mise.toml
make test
make build     # ./closeyourit-agent
```

The wire format is the `servers-sample/v1` contract in `contracts/servers-sample/v1`.

The Go module path is `github.com/bussolabs/closeyourit-agent`, the upstream repository, not this
one: build from a clone of this repository with `make build`; `go install` by module path is not
supported.

## Contributing

Pull requests are welcome. This repository is a published copy: accepted changes are applied to the
upstream source and come back here with the next release.

## License

MIT, see `LICENSE`. Portions derived from Beszel keep their MIT notice in `LICENSE.beszel`.
