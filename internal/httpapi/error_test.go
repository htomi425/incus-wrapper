package httpapi

import (
	"encoding/json"
	"github.com/htomi425/incus-wrapper/internal/incuspool"
	"net/http/httptest"
	"testing"
)

func TestEnvelope(t *testing.T) {
	for _, upstream := range []int{0, 403} {
		w := httptest.NewRecorder()
		id := RequestID(w)
		if upstream == 0 {
			Reject(w, 403, "role_denied")
		} else {
			WriteError(w, &incuspool.Error{Status: 403, Code: "incus_forbidden", Message: "Denied", UpstreamStatus: upstream})
		}
		var body struct {
			Error map[string]any `json:"error"`
		}
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || w.Code != 403 || body.Error["upstream_status"] != float64(upstream) || body.Error["request_id"] != id || id == "" || body.Error["code"] == nil || body.Error["message"] == nil {
			t.Fatal("invalid error envelope")
		}
	}
}
