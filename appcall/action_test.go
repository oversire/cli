package appcall

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestActionChanges(t *testing.T) {
	for name, want := range map[string]bool{
		"epic.list": false, "epic.scope": false, "mirror.read": false, "runbook.status": false, "project.review": false,
		"item.create": true, "settings.patch": true, "x.y": true,
		"project.setReview": true, "review.openPR": true, "review.mergePR": true,
	} {
		if got := (Action{Name: name}).Changes(); got != want {
			t.Errorf("%s: Changes() = %v, want %v", name, got, want)
		}
	}
}

func TestActionTimeoutMessageNamesWho(t *testing.T) {
	got := Action{Name: "item.setStatus", Args: json.RawMessage(`{"key":"ACME-1"}`)}.TimeoutMessage("mba")
	want := "mba did not answer in time. The change can be made already. Check it before you try again, for example with: oversire item show ACME-1."
	if got != want {
		t.Fatal(got)
	}
	got = Action{Name: "mirror.read"}.TimeoutMessage("mba")
	if got != "mba did not answer in time. Try again." {
		t.Fatal(got)
	}
}

func TestActionWithNoArgs(t *testing.T) {
	got := Action{Name: "item.create"}.TimeoutMessage("The app")
	if !strings.HasSuffix(got, "with: oversire item list.") {
		t.Fatal(got)
	}
}

func TestVendorListIsRead(t *testing.T) {
	if (Action{Name: "vendor.list"}).Changes() {
		t.Fatal("vendor.list changes data")
	}
	if (Action{Name: "vendor.skill"}).Changes() {
		t.Fatal("vendor.skill changes data")
	}
	if !(Action{Name: "vendor.run"}).Changes() {
		t.Fatal("vendor.run is a read")
	}
}

func TestVendorAccountReadsAreRead(t *testing.T) {
	for _, name := range []string{"vendorAccount.list", "vendorAccount.check"} {
		if (Action{Name: name}).Changes() {
			t.Fatal(name + " changes data")
		}
	}
	for _, name := range []string{"vendorAccount.add", "vendorAccount.remove"} {
		a := Action{Name: name, Args: json.RawMessage(`{"provider":"plane","token":"sekret"}`)}
		if !a.Changes() {
			t.Fatal(name + " is a read")
		}
		got := a.TimeoutMessage("The app")
		if !strings.HasSuffix(got, "with: oversire vendor account ls.") || strings.Contains(got, "sekret") {
			t.Fatal(got)
		}
	}
}

func TestVendorRunTimeoutMessage(t *testing.T) {
	got := Action{Name: "vendor.run", Args: json.RawMessage(`{"project":"OVERSIRE","args":["wi","list"]}`)}.TimeoutMessage("The app")
	if !strings.Contains(got, "a read command of the vendor CLI, with oversire vendor run.") || strings.Contains(got, "oversire item list") {
		t.Fatal(got)
	}
}

func TestVendorInstallTimeoutMessage(t *testing.T) {
	for _, name := range []string{"vendor.install", "vendor.remove"} {
		a := Action{Name: name, Args: json.RawMessage(`{"vendor":"plane"}`)}
		if got := a.TimeoutMessage("The app"); !a.Changes() || !strings.Contains(got, "with: oversire vendor ls.") {
			t.Fatal(name, got)
		}
	}
}
