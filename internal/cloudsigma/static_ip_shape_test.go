package cloudsigma

import (
	"encoding/json"
	"testing"
)

// CloudSigma accepts the static address as a plain string in a request but
// answers with a related-object link, so the projection must read both.
func TestIPv4ConfReadsBothAddressShapes(t *testing.T) {
	for name, body := range map[string]string{
		"request form":  `{"conf":"static","ip":"203.0.113.77"}`,
		"response form": `{"conf":"static","ip":{"resource_uri":"/api/2.0/ips/203.0.113.77/","uuid":"203.0.113.77"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			var conf IPv4Conf
			if err := json.Unmarshal([]byte(body), &conf); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if conf.Conf != "static" || conf.IP != "203.0.113.77" {
				t.Fatalf("got %+v", conf)
			}
		})
	}
	for _, body := range []string{`{"conf":"dhcp","ip":null}`, `{"conf":"dhcp"}`} {
		var conf IPv4Conf
		if err := json.Unmarshal([]byte(body), &conf); err != nil || conf.IP != "" || conf.Conf != "dhcp" {
			t.Fatalf("%s: got %+v, %v", body, conf, err)
		}
	}
	var conf IPv4Conf
	if err := json.Unmarshal([]byte(`{"conf":"static","ip":7}`), &conf); err == nil {
		t.Fatal("an address that is neither a string nor a link must not decode")
	}
}
