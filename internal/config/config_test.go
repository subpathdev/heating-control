package config

import "testing"

func TestParseDefaults(t *testing.T) {
	cfg, err := parse([]byte(`
broker: tcp://mosquitto:1883
dataDir: /data
rooms:
  - {id: office, label: Office, trv: trv-office, sensor: temperature-sensor-office}
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BaseTopic != "zigbee2mqtt" || cfg.MinTarget != 10 || cfg.MaxTarget != 25 {
		t.Fatalf("defaults not applied: %+v", cfg)
	}
}

func TestParseRejects(t *testing.T) {
	tests := map[string]string{
		"no broker":  `{dataDir: /d, rooms: [{id: a, label: A, trv: t}]}`,
		"no dataDir": `{broker: x, rooms: [{id: a, label: A, trv: t}]}`,
		"no rooms":   `{broker: x, dataDir: /d}`,
		"no trv":     `{broker: x, dataDir: /d, rooms: [{id: a, label: A}]}`,
		"duplicate":  `{broker: x, dataDir: /d, rooms: [{id: a, label: A, trv: t}, {id: a, label: B, trv: u}]}`,
		"same trv":   `{broker: x, dataDir: /d, rooms: [{id: a, label: A, trv: t}, {id: b, label: B, trv: t}]}`,
		"bad range":  `{broker: x, dataDir: /d, minTarget: 25, maxTarget: 10, rooms: [{id: a, label: A, trv: t}]}`,
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := parse([]byte(in)); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}
