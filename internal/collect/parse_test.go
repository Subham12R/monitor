package collect

import "testing"

func TestParseStubStatus(t *testing.T) {
	body := "Active connections: 291 \nserver accepts handled requests\n 16630948 16630948 31070465 \nReading: 6 Writing: 179 Waiting: 106 \n"
	m, err := parseStubStatus(body)
	if err != nil {
		t.Fatal(err)
	}
	if m["active"] != 291 || m["requests"] != 31070465 || m["waiting"] != 106 {
		t.Fatalf("got %v", m)
	}
}

func TestParseProm(t *testing.T) {
	body := `# HELP livekit_room_total rooms
livekit_room_total{node="a"} 2
livekit_room_total{node="b"} 3
livekit_jitter_us_sum{kind="audio"} 300
livekit_jitter_us_count{kind="audio"} 3
`
	m := parseProm(body)
	if v, _ := promValue(m, "livekit_room_total"); v != 5 {
		t.Fatalf("rooms %v", v)
	}
	if v, _ := promValue(m, "livekit_jitter_us"); v != 100 {
		t.Fatalf("jitter %v", v)
	}
}
