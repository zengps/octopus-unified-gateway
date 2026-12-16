package model

import (
	"net/http"
	"testing"
)

func TestApplyCustomHeaders(t *testing.T) {
	target := http.Header{}
	target.Set("Version", "client-sent")
	target.Set("X-Api-Key", "upstream-key")
	target.Set("X-Session", "abc")
	ApplyCustomHeaders([]CustomHeader{
		{Op: CustomHeaderOpDelete, HeaderKey: "version"},
		{Op: CustomHeaderOpDelete, HeaderKey: "x-api-key"},
		{HeaderKey: "X-Api-Key", HeaderValue: "override"},
		{Op: CustomHeaderOpDelete, HeaderKey: "X-Session"},
		{HeaderKey: "X-Trace", HeaderValue: "s-{client_header:x-session}"},
		{HeaderKey: "X-Empty", HeaderValue: ""},
	}, target, nil)
	if _, ok := target["Version"]; ok {
		t.Errorf("delete left Version=%q", target.Get("Version"))
	}
	if got := target.Get("X-Api-Key"); got != "upstream-key" {
		t.Errorf("credential header changed to %q", got)
	}
	if got := target.Get("X-Trace"); got != "s-abc" {
		t.Errorf("placeholder: X-Trace=%q", got)
	}
	if _, ok := target["X-Session"]; ok {
		t.Error("deleted source header remains")
	}
	if _, ok := target["X-Empty"]; ok {
		t.Error("empty set value was written")
	}
}
