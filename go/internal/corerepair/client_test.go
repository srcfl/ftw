package corerepair

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCoreRepairPinnedWorkerReceipt(t *testing.T) {
	token := strings.Repeat("a", 64)
	job := Job{ID: strings.Repeat("1", 32), BaseCommit: strings.Repeat("2", 40), Suite: "api", SHA256: strings.Repeat("3", 64), Patch: "diff"}
	for _, tc := range []struct {
		name      string
		badPin    bool
		badID     bool
		wrongBase bool
		redirect  bool
	}{
		{name: "exact worker"},
		{name: "wrong certificate", badPin: true},
		{name: "wrong receipt ID", badID: true},
		{name: "unprepared source", wrongBase: true},
		{name: "redirect", redirect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+token {
					t.Error("worker token missing")
				}
				switch r.Method + " " + r.URL.Path {
				case "GET /v1/ready":
					if tc.redirect {
						http.Redirect(w, r, "/wrong", http.StatusFound)
						return
					}
					base := job.BaseCommit
					if tc.wrongBase {
						base = strings.Repeat("4", 40)
					}
					_ = json.NewEncoder(w).Encode(map[string]string{"base_commit": base})
				case "POST /v1/test":
					if tc.wrongBase {
						t.Error("patch sent to a worker with the wrong source")
					}
					var got Job
					if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got != job {
						t.Errorf("unexpected job: %+v, %v", got, err)
					}
					id := job.ID
					if tc.badID {
						id = strings.Repeat("8", 32)
					}
					exit := 0
					receipt := Receipt{
						Schema: 1, BaseCommit: job.BaseCommit, BaseArchiveSHA256: strings.Repeat("5", 64),
						PatchSHA256: job.SHA256, CandidateSHA256: strings.Repeat("6", 64),
						Suite: job.Suite, BinaryStartupCheck: "passed", ImageID: "sha256:" + strings.Repeat("7", 64),
						Status: "passed", Stage: "complete", ExitCode: &exit,
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "receipt": receipt})
				default:
					t.Error("request escaped the fixed worker routes")
				}
			}))
			server.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
			server.StartTLS()
			defer server.Close()
			digest := sha256.Sum256(server.Certificate().Raw)
			pin := hex.EncodeToString(digest[:])
			if tc.badPin {
				pin = strings.Repeat("0", 64)
			}
			client, err := NewClient(server.URL, token, pin)
			if err != nil {
				t.Fatal(err)
			}
			result, err := client.Test(context.Background(), job)
			wantError := tc.badPin || tc.badID || tc.wrongBase || tc.redirect
			if (err != nil) != wantError || (!wantError && result.Status != "passed") {
				t.Fatalf("receipt %+v, error %v", result, err)
			}
		})
	}
}
