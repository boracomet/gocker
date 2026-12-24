package core

import (
	"encoding/json"
	"testing"
)

func TestAnAppSurvivesJSON(t *testing.T) {
	for _, tags := range []Tags{"", "shop", "shop,client A"} {
		in := App{ID: "app_1", Name: "Blog", Tags: tags, Compose: Compose{File: "compose.yaml", Service: "web"}}
		b, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		var out App
		if err := json.Unmarshal(b, &out); err != nil || out != in {
			t.Errorf("%s: %+v %v", b, out, err)
		}
	}
}
