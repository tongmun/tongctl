package desk

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestSignedReleaseSelection(t *testing.T) {
	public, key, e := ed25519.GenerateKey(nil)
	if e != nil {
		t.Fatal(e)
	}
	const version = "0.0.1"
	data, _ := json.Marshal(releaseMeta{Schema: 1, Name: "tongmun", Version: version, Requires: map[string]string{}, Parts: map[string]releasePart{"tongmun": {Version: version}}})
	sig := ed25519.Sign(key, data)
	c := newCatalog()
	c.key = public
	c.client.Transport = releaseTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.github.com" {
			return releaseReply(200, `[{"tag_name":"v0.2.1","assets":[{"name":"release.json"}]},{"tag_name":"v0.0.1","draft":true},{"tag_name":"v0.0.1","assets":[{"name":"release.json"}]}]`), nil
		}
		if !strings.HasPrefix(r.URL.String(), releaseBase("tongmun", version)) {
			t.Fatal("unrequested version")
		}
		if strings.HasSuffix(r.URL.Path, ".sig") {
			return releaseReply(200, string(sig)), nil
		}
		return releaseReply(200, string(data)), nil
	})
	list, e := c.candidates(t.Context(), "tongmun")
	if e != nil || len(list) != 1 || list[0].Version != version {
		t.Fatal(e)
	}
	data = append(data, ' ')
	if _, e = c.candidates(t.Context(), "tongmun"); e == nil {
		t.Fatal("accepted altered metadata")
	}
}
