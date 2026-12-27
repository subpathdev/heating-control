# Architecture

```mermaid
flowchart LR
    phone["Phone page"] -->|"REST :8080"| web["internal/web"]
    agent["Assistant"] -->|"MCP :8081"| mcp["internal/mcpserver"]
    web --> controller["internal/controller<br/>rooms, targets, airing, away"]
    mcp --> controller
    controller -->|"thermostat port"| mqtt["internal/mqtt"]
    controller -->|"storage port"| sqlite["internal/sqlite"]
    mqtt <-->|MQTT| z2m["Broker and Zigbee2MQTT"] <--> trv["Thermostats"]
    sqlite --> db[("heating-control.db")]
```

The controller is the domain. It talks to the thermostats and to storage through ports, so the rules can be tested without MQTT or a database. The page and the MCP tools use the same controller, so both follow the same rules.

Only what can't come back from the thermostats is saved: running airing and away periods. Everything else is rebuilt from the thermostats' reports after a restart.
