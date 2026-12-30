package grafanawebhook

import (
	"context"
	"testing"
)

// Grafana 把状态原因写在注解里（ngalert models.StateReasonAnnotation），而不是标签里。
// 规则的 "No Data" / "Error" 处理设为 Alerting 或 Keep Last State 时，告警名保持规则名、
// status 为 firing，这条注解是唯一能区分“断采”与“低流量”的证据。
func TestClassifyReadsStateReasonFromAnnotations(t *testing.T) {
	cases := []struct {
		name       string
		status     string
		reason     string
		wantSignal SignalKind
		wantState  LifecycleState
	}{
		{"no data as alerting", "firing", "NoData", SignalNoData, StateNoData},
		{"no data keeps last state", "firing", "NoData, KeepLast", SignalNoData, StateNoData},
		{"error as alerting", "firing", "Error", SignalCollectionError, StateCollectionError},
		{"error keeps last state", "firing", "Error, KeepLast", SignalCollectionError, StateCollectionError},
		{"resolved because data disappeared", "resolved", "NoData", SignalNoData, StateResolved},
		// 与采集无关的原因不改变分类。
		{"rule updated", "resolved", "Updated", SignalMetricAlert, StateResolved},
		{"series gone", "resolved", "MissingSeries", SignalMetricAlert, StateResolved},
		{"no reason", "firing", "", SignalMetricAlert, StateFiring},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alert := RawAlert{
				Status:      tc.status,
				Labels:      map[string]string{"alertname": "NodeTrafficLow"},
				Annotations: map[string]string{"summary": "traffic is low"},
			}
			if tc.reason != "" {
				alert.Annotations["grafana_state_reason"] = tc.reason
			}
			signal, state, _, err := NewClassifier().Classify(alert)
			if err != nil {
				t.Fatal(err)
			}
			if signal != tc.wantSignal || state != tc.wantState {
				t.Fatalf("got (%s, %s), want (%s, %s)", signal, state, tc.wantSignal, tc.wantState)
			}
		})
	}
}

// 完整接收链路：规则名不变、只有注解说明原因的断采，绝不能成为可执行告警。
func TestNoDataAsAlertingIsNeverActionable(t *testing.T) {
	const exampleServerID = "srv_11111111-1111-1111-1111-111111111111"
	store := NewMemoryStore(WithMemoryServers(exampleServerID))
	processor := NewProcessor(store, NewNormalizer("grafana", WithMapper(NewMapper(store, store))))
	body := []byte(`{"status":"firing","alerts":[{"status":"firing",
		"labels":{"alertname":"NodeTrafficLow","server_id":"` + exampleServerID + `"},
		"annotations":{"summary":"traffic is low","grafana_state_reason":"NoData"},
		"startsAt":"2026-12-24T10:00:00Z","fingerprint":"fp-nodata-as-alerting"}]}`)
	result, err := processor.ProcessPayload(context.Background(), body)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Events) != 1 {
		t.Fatalf("events = %d, want 1", len(result.Events))
	}
	event := result.Events[0]
	if event.ServerID != exampleServerID {
		t.Fatalf("server_id = %q, want it resolved so the test proves the signal is what blocks", event.ServerID)
	}
	if event.IsActionableAlert() {
		t.Fatalf("a collection gap became actionable: signal=%s state=%s", event.SignalKind, event.State)
	}
}
