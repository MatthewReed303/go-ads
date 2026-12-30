// SPDX-License-Identifier: MIT

package interop

import (
	"errors"
	"slices"
	"testing"
)

func TestSelection(t *testing.T) {
	known := []string{"beckhoff-dotnet", "adslib", "ads-rs"}
	for _, bad := range []string{"nothing", "adslib,", ",", "adslib,adslib", "otfabric, otfabric", "ADSLIB"} {
		if s, err := ParseSelection(bad, known); err == nil {
			t.Errorf("%q: %v", bad, s)
		}
	}
	none, err := ParseSelection(" ", known)
	if err != nil || none.Set() || !none.Has("adslib") || !none.Has(Own) || !slices.Equal(none.List(known), known) || !slices.Equal(none.Of(known[:2], true), known[:2]) {
		t.Error(none, err)
	}
	if use, reason := none.Server("beckhoff-dotnet", "beckhoff-dotnet"); use != "beckhoff-dotnet" || reason != "" || none.Client("ads-rs") != "" || none.Any("adslib") != "adslib" {
		t.Error(use, reason)
	}
	own, err := ParseSelection("otfabric", known)
	if err != nil || !own.Set() || own.Has("adslib") || !own.Has(Own) || own.String() != "otfabric" || !slices.Equal(own.List(known), []string{Own}) {
		t.Error(own, err)
	}
	if got := own.Of(known, false); len(got) != 0 {
		t.Error(got)
	}
	if got := own.Of(known[:1], true); !slices.Equal(got, []string{Own}) {
		t.Error(got)
	}
	if use, reason := own.Server("beckhoff-dotnet", "beckhoff-dotnet"); use != Own || reason != "" {
		t.Error(use, reason)
	}
	if use, reason := own.Server("ads-rs", "beckhoff-dotnet"); use != "" || reason != "needs the adapter ads-rs, and ADS_INTEROP_ADAPTERS is otfabric" {
		t.Error(use, reason)
	}
	if own.Client("adslib") == "" || own.Client(Own) != "" || own.Any("adslib") != Own {
		t.Error("client")
	}
	two, err := ParseSelection(" ads-rs , otfabric,adslib", known)
	if err != nil || !slices.Equal(two.List(nil), []string{"ads-rs", Own, "adslib"}) || !slices.Equal(two.Of(known, true), []string{"adslib", "ads-rs", Own}) || two.Any("adslib") != "adslib" || two.Any("pyads") != "ads-rs" {
		t.Error(two, err)
	}
	if use, _ := two.Server("adslib", "beckhoff-dotnet"); use != "adslib" {
		t.Error(use)
	}
}

func TestImage(t *testing.T) {
	pinned := map[string]string{"ads-rs": "pinned", Own: "never"}
	env := map[string]string{"ADS_INTEROP_ADS_RS_IMAGE": "other"}
	getenv := func(k string) string { return env[k] }
	if got, err := Image("ads-rs", pinned, getenv); got != "other" || err != nil {
		t.Error(got, err)
	}
	if got, err := Image("ads-rs", pinned, func(string) string { return "" }); got != "pinned" || err != nil {
		t.Error(got, err)
	}
	for _, adapter := range []string{Own, "unknown"} {
		if got, err := Image(adapter, pinned, getenv); got != "" || !errors.Is(err, ErrNoImage) {
			t.Error(got, err)
		}
	}
	env["ADS_INTEROP_OTFABRIC_IMAGE"] = "built"
	if got, err := Image(Own, pinned, getenv); got != "built" || err != nil {
		t.Error(got, err)
	}
}
