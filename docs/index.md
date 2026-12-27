# heating-control

A small web page to set the heating per room from a phone on the home network: change a target temperature, air a room for a few minutes, or lower every room while away. It controls Sonoff TRVZB thermostats through Zigbee2MQTT. Assistants can do the same over MCP.

![The heating page at phone width](screenshot.png){ width="300" }

| Page | What it answers |
| :--- | :--- |
| [Architecture](architecture.md) | How the parts fit and what is saved |
| [Running it](operations.md) | Configuration, ports, login, health and metrics |

The rules of airing and away, the MCP tools and the requirements are in the [README](https://github.com/subpathdev/heating-control/blob/main/README.md); the REST contract is [`internal/api/openapi.yaml`](https://github.com/subpathdev/heating-control/blob/main/internal/api/openapi.yaml).
