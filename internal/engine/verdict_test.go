package engine

import (
	"testing"

	"aigentum/internal/fusion"
)

func TestExtractVerdictRawJSON(t *testing.T) {
	v, ok := extractVerdict(`{"verdict":"adopt","model":"mimo-v2.5","reason":"clean diff"}`)
	if !ok || v.Verdict != "adopt" || v.Model != "mimo-v2.5" {
		t.Fatalf("got %+v ok=%v", v, ok)
	}
}

func TestExtractVerdictFencedWithProse(t *testing.T) {
	text := `Based on my review, agent 2 has the most robust approach.

Some analysis here...

` + "```json\n" + `{"verdict": "redo", "reason": "all diffs broke tests"}` + "\n```" + `

Hope this helps.`
	v, ok := extractVerdict(text)
	if !ok || v.Verdict != "redo" {
		t.Fatalf("got %+v ok=%v", v, ok)
	}
}

func TestExtractVerdictNestedJSON(t *testing.T) {
	text := `Review done. {"verdict":"reject","reason":{"a":1}} bye.`
	v, ok := extractVerdict(text)
	if !ok || v.Verdict != "reject" {
		t.Fatalf("got %+v ok=%v", v, ok)
	}
}

func TestExtractVerdictInvalid(t *testing.T) {
	cases := []string{
		"",
		"no json here at all",
		`{"verdict":"adopt","reason":"missing model"}`,          // adopt 缺 model
		`{"verdict":"adopt","model":"","reason":"empty model"}`, // 空 model
		`{"verdict":"nonsense","model":"x"}`,                    // 非法 verdict
		`{"other": true}`,
	}
	for _, c := range cases {
		if _, ok := extractVerdict(c); ok {
			t.Fatalf("should reject: %q", c)
		}
	}
}

func TestBalancedJSONObjects(t *testing.T) {
	objs := balancedJSONObjects(`pre {"a":{"b":"}"},"c":1} mid {"d":2} post`)
	if len(objs) != 2 || objs[0] != `{"a":{"b":"}"},"c":1}` || objs[1] != `{"d":2}` {
		t.Fatalf("got %q", objs)
	}
}

func TestVerdictTypeAlias(t *testing.T) {
	var v Verdict = fusion.Verdict{Verdict: "reject"}
	if v.Verdict != "reject" {
		t.Fatal("alias broken")
	}
}
