package desk

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestCertManExclusive(t *testing.T) {
	for _, c := range []modeChoice{{}, {mode: "local"}, {mode: "remote", cloud: "eks"}, {mode: "remote", cloud: "ec2"}, {mode: "remote"}} {
		expected := c.mode == "remote" && c.cloud == ""
		if c.requiresCertMan() != expected {
			t.Fatalf("policy rejected %+v", c)
		}
		k := newBundleKit(t)
		k.write(t)
		if _, err := componentIndex([]byte(k.root), withCertMan(initComponents, c.requiresCertMan())); (err != nil) != expected {
			t.Fatalf("legacy contract %+v %v", c, err)
		}
		k.index["certman"] = k.index["auditman"]
		data, _ := json.Marshal(obj{"version": 1, "components": k.index})
		if _, err := componentIndex(data, withCertMan(initComponents, c.requiresCertMan())); (err == nil) != expected {
			t.Fatalf("certman contract %+v %v", c, err)
		}
	}
	if slices.Contains(initComponents, "certman") || slices.Contains(requiredRepos, "certman") {
		t.Fatal("global mutation")
	}
}
func TestCertManTrustAndRegistry(t *testing.T) {
	m, err := makeInputs("admin@example.org", false)
	if err != nil {
		t.Fatal(err)
	}
	prior := bytes.Clone(m["ConfigMap/msgman/msgman-client-ca"]["ca.crt"])
	if err = certManTrust(m); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(m["ConfigMap/msgman/msgman-client-ca"]["ca.crt"], append(prior, m["certman/certman-issuer-ca"]["tls.crt"]...)) {
		t.Fatal("unexpected CA chain")
	}
	if !bytes.Equal(m["ConfigMap/certman/certman-msgman-ca"]["ca.crt"], m["msgman/msgman-issuer-ca"]["tls.crt"]) {
		t.Fatal("server CA mismatch")
	}
	b := &initBundle{}
	for _, name := range withCertMan(initComponents, true) {
		b.Parts = append(b.Parts, initPart{Name: name, Version: "0.0.1"})
	}
	plan := []installResource{{kind: "ConfigMap", name: "trman-catalog-test", part: "trman", ns: "trman", data: obj{"immutable": true, "data": obj{"catalog.json": "{}", "installed.json": `{"items":[]}`}}}}
	if err = initialRegistry(plan, b); err != nil {
		t.Fatal(err)
	}
	var records obj
	if json.Unmarshal([]byte(word(child(plan[0].data, "data"), "installed.json")), &records) != nil || len(array(records, "items")) != 8 || word(object(array(records, "items")[7]), "name") != "certman" {
		t.Fatal("missing registry")
	}
}
func TestCertManBootContract(t *testing.T) {
	key := relayTestPublic(14)
	boot, err := relayUserData(relayTestPublic(31), "1.2.3.4", "site.example.org", "Z1")
	if err != nil {
		t.Fatal(err)
	}
	text, err := certManBoot(boot, key, "site.example.org")
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"restrict,command=", "certbot renew --cert-name", "127.0.0.1:443", "-verify_hostname", "-verify_return_error", "disk_fingerprint", key} {
		if !strings.Contains(text, field) {
			t.Fatal(field)
		}
	}
	if strings.Contains(text, "--force-renewal") || strings.Contains(text, "PRIVATE KEY") {
		t.Fatal("invalid boot")
	}
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write([]byte(text))
	w.Close()
	if n := base64.StdEncoding.EncodedLen(b.Len()); n > 8192 {
		t.Fatal(n)
	}
	cmd := exec.Command("bash", "-n")
	cmd.Stdin = strings.NewReader(text)
	if err = cmd.Run(); err != nil {
		t.Fatal(err)
	}
	a := remoteSite{certMan: true}
	if !strings.Contains(a.template(hostRegion), "OriginData") || a.template(edgeRegion) != globalStack {
		t.Fatal("bad template")
	}
}

func TestKoreaSetupRequiresExplicitConsentAndAnonymousCheck(t *testing.T) {
	for _, v := range []struct {
		answer, cloud       string
		cert, checked, want bool
	}{
		{"한국", "", true, true, true}, {"y", "", true, true, false}, {"", "", true, true, false}, {"한국", "", true, false, false}, {"한국", "", false, true, false}, {"한국", "eks", true, true, false}, {"한국", "ec2", true, true, false},
	} {
		a := remoteSite{setupChoice: v.answer, cloud: v.cloud, certMan: v.cert, anonymousChecked: v.checked}
		if a.koreaSetup() != v.want {
			t.Fatalf("unexpected setup scope %+v", v)
		}
	}
}
