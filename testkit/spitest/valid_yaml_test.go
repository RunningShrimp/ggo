package spitest

import "testing"

func TestValidYAML(t *testing.T) {
	valid := []string{
		"port: 8080\n",
		"url: http://127.0.0.1:8080/api\nhosts: [a, b]\n",
		"---\nserver:\n  addr: ':8080'\n  tls: true # inline comment\n",
		"items:\n  - name: api\n    port: 8080\n  - name: worker\n",
		"msg: \"a: b # not a comment\"\nsingle: 'it''s: ok'\n",
		"cert: |\n  line1\n  \tindented\n  line2\nnext: 1\n",
		"desc: >-\n  folded text\n  continues\n",
		"flow: {\n  a: [1, 2],\n  b: {c: 3}\n}\n",
		"good: [1, 2]",
		"multiline: first\n  continued\n",
		"nested:\n  empty:\n  key: value\n",
	}
	for _, raw := range valid {
		if !validYAML([]byte(raw)) {
			t.Errorf("validYAML rejected valid YAML:\n%q", raw)
		}
	}

	invalid := []string{
		"",
		"   \n# only comment\n",
		"---\n...\n",
		"[unclosed",
		"{a: 1",
		"key: \"unclosed",
		"key: 'unclosed",
		"a: b: c",
		": value",
		"\tkey: 1",
		"bad: [1, 2}}",
		"just garbage",
		"foo\x00bar",
		string([]byte{0xff, 0xfe}),
	}
	for _, raw := range invalid {
		if validYAML([]byte(raw)) {
			t.Errorf("validYAML accepted malformed YAML:\n%q", raw)
		}
	}
}
