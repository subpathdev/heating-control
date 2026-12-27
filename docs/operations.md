# Running it

## Configuration

The program reads a YAML file, `-config` (default `/etc/heating-control/config.yaml`). The Helm chart writes it from the `config` value.

| Key | Default | Meaning |
| :--- | :--- | :--- |
| `broker` | required | MQTT broker, for example `tcp://mosquitto:1883` |
| `clientId` | `heating-control` | Must be unique on the broker |
| `baseTopic` | `zigbee2mqtt` | Zigbee2MQTT base topic |
| `minTarget`, `maxTarget` | `10`, `25` | Allowed target temperatures in °C |
| `rooms` | at least one | `id`, `label`, `trv`, optional `sensor` |
| `allowedHosts` | empty | DNS names the page is reached by; IP addresses and `localhost` always work |
| `dataDir` | required | Writable directory that survives a restart |

## Ports and login

| Port | Serves |
| :--- | :--- |
| 8080 | Page, REST API, `/healthz`, `/readyz`, `/metrics` |
| 8081 | MCP at `/mcp` |

**Neither has a login.** Keep the page on the home network and publish the MCP port only through a gateway that authenticates callers.

## Metrics

| Metric | Meaning |
| :--- | :--- |
| `heating_control_commands_total` | Commands sent to thermostats, by `trv`, `command` and `result` |
| `heating_control_check_up` | 1 if the health check passes, by `check` |
| `heating_control_room_target_celsius`, `heating_control_room_airing`, `heating_control_room_command_failed` | Per room, see [`internal/metrics`](https://github.com/subpathdev/heating-control/blob/main/internal/metrics/metrics.go) |
| `heating_control_build_info` | Always 1, labelled with the version |

The Go runtime and process metrics are included too.

## Run and test locally

```bash
go run ./cmd/heating-control -config config.yaml
```

```bash
go test -race ./...
```

Running needs an MQTT broker; without thermostats the rooms show no readings. Back up the database with `heating-control backup <file>` while it runs.
