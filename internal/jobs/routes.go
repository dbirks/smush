// HTTP surface for the job queue (J-01): submit, get, list and cancel jobs.
// Callable by devices and by admins; the app (and, for devices, the device id)
// always comes from the authenticated actor, never from the request body.

package jobs

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// submitBody is the POST /apps/{id}/jobs request envelope.
type submitBody struct {
	Type           string          `json:"type"`
	IdempotencyKey string          `json:"idempotencyKey"`
	Payload        json.RawMessage `json:"payload"`
	MaxAttempts    int             `json:"maxAttempts"`
	TimeoutMs      int             `json:"timeoutMs"`
}

// jobView is the client-visible job representation. Internal fields (payload, lease,
// idempotency key) are not exposed.
type jobView struct {
	ID          string          `json:"id"`
	AppID       string          `json:"appId"`
	Type        string          `json:"type"`
	State       State           `json:"state"`
	Attempt     int             `json:"attempt"`
	MaxAttempts int             `json:"maxAttempts"`
	CreatedAt   time.Time       `json:"createdAt"`
	UpdatedAt   time.Time       `json:"updatedAt"`
	FinishedAt  *time.Time      `json:"finishedAt"`
	Result      json.RawMessage `json:"result"`
	Error       *httpx.Problem  `json:"error"`
}

func viewJob(j *Job) jobView {
	return jobView{
		ID:          j.ID,
		AppID:       j.AppID,
		Type:        j.Type,
		State:       j.State,
		Attempt:     j.Attempt,
		MaxAttempts: j.MaxAttempts,
		CreatedAt:   j.CreatedAt.UTC(),
		UpdatedAt:   j.UpdatedAt.UTC(),
		FinishedAt:  j.FinishedAt,
		Result:      j.Result,
		Error:       j.Error,
	}
}

func viewJobs(js []Job) []jobView {
	out := make([]jobView, 0, len(js))
	for i := range js {
		out = append(out, viewJob(&js[i]))
	}
	return out
}

// Routes returns the job endpoints, mounted under /api/v1.
func Routes(q *Queue) []httpx.Route {
	submit := func(w http.ResponseWriter, r *http.Request) error {
		appID := r.PathValue("id")
		actor, err := authorize(r, appID)
		if err != nil {
			return err
		}
		var body submitBody
		if err := httpx.DecodeJSON(r, &body); err != nil {
			return err
		}
		deviceID := ""
		if actor.Kind == httpx.ActorDevice {
			deviceID = actor.ID
		}
		job, created, err := q.Submit(r.Context(), SubmitRequest{
			AppID:          appID,
			DeviceID:       deviceID,
			Type:           body.Type,
			IdempotencyKey: body.IdempotencyKey,
			Payload:        body.Payload,
			MaxAttempts:    body.MaxAttempts,
			TimeoutMs:      body.TimeoutMs,
		})
		if err != nil {
			return err
		}
		status := http.StatusCreated
		if !created {
			status = http.StatusOK
		}
		return httpx.WriteJSON(w, status, viewJob(job))
	}

	get := func(w http.ResponseWriter, r *http.Request) error {
		appID, err := appParam(r)
		if err != nil {
			return err
		}
		if _, err := authorize(r, appID); err != nil {
			return err
		}
		job, err := q.Get(r.Context(), appID, r.PathValue("id"))
		if err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, viewJob(job))
	}

	cancel := func(w http.ResponseWriter, r *http.Request) error {
		appID, err := appParam(r)
		if err != nil {
			return err
		}
		if _, err := authorize(r, appID); err != nil {
			return err
		}
		job, err := q.Cancel(r.Context(), appID, r.PathValue("id"))
		if err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, viewJob(job))
	}

	list := func(w http.ResponseWriter, r *http.Request) error {
		appID := r.PathValue("id")
		if _, err := authorize(r, appID); err != nil {
			return err
		}
		state := State(strings.TrimSpace(r.URL.Query().Get("state")))
		if state != "" && !knownState(state) {
			return httpx.Errorf(httpx.CodeInvalidArgument, "unknown job state %q", string(state))
		}
		jobList, err := q.List(r.Context(), appID, state, httpx.Limit(r))
		if err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, httpx.Page[jobView]{Items: viewJobs(jobList)})
	}

	return []httpx.Route{
		{Method: http.MethodPost, Pattern: "/apps/{id}/jobs", Auth: httpx.AuthAny, Scope: "dev",
			MaxBody: 320 * 1024, Handler: submit},
		{Method: http.MethodGet, Pattern: "/apps/{id}/jobs", Auth: httpx.AuthAny, Scope: "dev", Handler: list},
		{Method: http.MethodGet, Pattern: "/jobs/{id}", Auth: httpx.AuthAny, Scope: "dev", Handler: get},
		{Method: http.MethodPost, Pattern: "/jobs/{id}/cancel", Auth: httpx.AuthAny, Scope: "dev", Handler: cancel},
	}
}

// authorize checks the actor kind and its app restriction.
func authorize(r *http.Request, appID string) (*httpx.Actor, error) {
	actor := httpx.ActorFrom(r.Context())
	if appID == "" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "appId is required")
	}
	if actor.Kind == httpx.ActorAnonymous {
		return nil, httpx.Errorf(httpx.CodeUnauthenticated, "authentication required")
	}
	if !actor.AllowsApp(appID) {
		return nil, httpx.Errorf(httpx.CodeForbidden, "not allowed for app %q", appID)
	}
	return actor, nil
}

// appParam resolves the app scope for the /jobs/{id} routes, which carry it as ?app=.
func appParam(r *http.Request) (string, error) {
	appID := strings.TrimSpace(r.URL.Query().Get("app"))
	if appID == "" {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "app query parameter is required")
	}
	return appID, nil
}
