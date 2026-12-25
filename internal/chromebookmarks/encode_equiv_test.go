package chromebookmarks

import (
	"bytes"
	"encoding/json"
	"math/rand"
	"strconv"
	"testing"
)

func TestProp_WriteIndentedJSONMatchesStdlibMarshalIndent(t *testing.T) {
	weirdStrings := []string{
		"", "plain", `quote"here`, `back\slash`, "line\nbreak\r\t",
		"<script>&amp;></script>", "中文书签 🚀", "sep\u2028and\u2029",
		"ctrl\x00\x01\x1f",
	}
	for seed := int64(1); seed <= 10; seed++ {
		rng := rand.New(rand.NewSource(seed))
		children := make([]any, 0, 12)
		for i := 0; i < 12; i++ {
			children = append(children, map[string]any{
				"id":         strconv.Itoa(i + 10),
				"type":       "url",
				"name":       weirdStrings[rng.Intn(len(weirdStrings))],
				"url":        "https://example.com/?a=1&b=<2>",
				"date_added": json.Number("13345678901234567"),
				"empty_arr":  []any{},
				"empty_obj":  map[string]any{},
				"flag":       rng.Intn(2) == 0,
				"nil_val":    nil,
			})
		}
		doc := map[string]any{
			"version": json.Number("1"),
			"roots": map[string]any{
				"bookmark_bar": map[string]any{
					"id":       "1",
					"type":     "folder",
					"name":     weirdStrings[rng.Intn(len(weirdStrings))],
					"children": children,
				},
			},
		}
		var buf bytes.Buffer
		if err := writeIndentedJSON(&buf, doc); err != nil {
			t.Fatalf("seed=%d writeIndentedJSON: %v", seed, err)
		}
		want, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			t.Fatalf("seed=%d MarshalIndent: %v", seed, err)
		}
		want = append(want, '\n')
		if !bytes.Equal(buf.Bytes(), want) {
			t.Fatalf("seed=%d output diverged from encoding/json.MarshalIndent", seed)
		}
	}
}
