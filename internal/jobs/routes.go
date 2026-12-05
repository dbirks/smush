// HTTP surface for the job queue (J-01): submit, get, list and cancel jobs.
// Callable by devices and by admins; the app (and, for devices, the device id)
// always comes from the authenticated actor, never from the request body.

package jobs

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/permissions"
)

// submitBody is the POST /apps/{id}/jobs request envelope.
type submitBody struct {
	Type           string          `json:"type"`
	IdempotencyKey string          `json:"idempotencyKey"`
	Payload        json.RawMessage `json:"payload"`
	MaxAttempts    int             `json:"maxAttempts"`
	TimeoutMs      int             `json:"timeoutMs"`
}

// JobView is the client-visible job representation. Internal fields (payload, lease,
// idempotency key) are not exposed. Exported as a pure rename of the former package-private
// jobView, no behaviour change, so internal/api can pin its JSON tags against the Job schema
// in api/openapi.json.
type JobView struct {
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

func viewJob(j *Job) JobView {
	return JobView{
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
		Error:       maskInternalError(j.Error),
	}
}

// maskInternalError renders an INTERNAL job problem with the fixed client message, keeping
// its code and retryability. Job error_json written before RR47-002 was fixed stored the raw
// handler text (SQL driver output, filesystem paths, subprocess stderr) and these views are
// served verbatim inside a successful 200 body, so the mask is applied on read as well as on
// write. The stored row is left untouched for operators and reconciliation tooling.
func maskInternalError(p *httpx.Problem) *httpx.Problem {
	if p == nil || p.Code != httpx.CodeInternal {
		return p
	}
	if p.Message == internalErrorMessage && p.Details == nil {
		return p
	}
	return &httpx.Problem{Code: p.Code, Message: internalErrorMessage, Retryable: p.Retryable}
}

func viewJobs(js []Job) []JobView {
	out := make([]JobView, 0, len(js))
	for i := range js {
		out = append(out, viewJob(&js[i]))
	}
	return out
}

// RouteDeps resolves the deployed generation and its declared job policies.
type Authorizer interface {
	Authorize(context.Context, string, string, string, []string, string, int) (permissions.Decision, error)
}

type RouteDeps struct {
	Authorizer  Authorizer
	Requested   func(context.Context, string) ([]string, string, error)
	Deployments func(context.Context, string, string) (bool, error)
	Resolve     func(context.Context, string, *httpx.Actor) (int64, map[string]bool, error)
}

// Routes returns the job endpoints, mounted under /api/v1.
func Routes(q *Queue, deps RouteDeps) []httpx.Route {
	submit := func(w http.ResponseWriter, r *http.Request) error {
		appID := r.PathValue("id")
		actor, err := deps.authorize(r, appID, "jobs.submit")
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
		req := SubmitRequest{
			AppID:          appID,
			DeviceID:       deviceID,
			Type:           body.Type,
			IdempotencyKey: body.IdempotencyKey,
			Payload:        body.Payload,
			MaxAttempts:    body.MaxAttempts,
			TimeoutMs:      body.TimeoutMs,
		}
		existing, found, err := q.lookupIdempotent(r.Context(), appID, deviceID, body.IdempotencyKey)
		if err != nil {
			return err
		}
		if found {
			// The resubmit is compared against the stored job's own
			// server-resolved fields: the backend may have rotated since the
			// original submit, and an idempotent resubmit must still return the
			// stored job, not conflict on a generation the client never named.
			probe := req
			probe.Generation = existing.Generation
			probe.SafeToRetry = existing.SafeToRetry
			opHash, err := q.OperationHashFor(probe)
			if err != nil {
				return err
			}
			if err := q.sameOperationOrConflict(r.Context(), existing, opHash); err != nil {
				return err
			}
			return httpx.WriteJSON(w, http.StatusOK, viewJob(existing))
		}
		var generation int64
		var safe bool
		if deps.Resolve != nil {
			var kinds map[string]bool
			generation, kinds, err = deps.Resolve(r.Context(), appID, actor)
			if err != nil {
				return err
			}
			if generation == 0 {
				return httpx.Errorf(httpx.CodeUnavailable, "app has no deployed backend")
			}
			var declared bool
			safe, declared = kinds[body.Type]
			if !declared {
				return httpx.Errorf(httpx.CodeInvalidArgument, "job type %q is not declared in smush.toml [[backend.jobs]]", body.Type)
			}
			req.Generation = generation
			req.SafeToRetry = safe
		}
		job, created, err := q.Submit(r.Context(), req)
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
		if _, err := deps.authorize(r, appID, "jobs.get"); err != nil {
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
		if _, err := deps.authorize(r, appID, "jobs.cancel"); err != nil {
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
		if _, err := deps.authorize(r, appID, "jobs.list"); err != nil {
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
		return httpx.WriteJSON(w, http.StatusOK, httpx.Page[JobView]{Items: viewJobs(jobList)})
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
func (d RouteDeps) authorize(r *http.Request, appID, method string) (*httpx.Actor, error) {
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
	if actor.Kind == httpx.ActorDevice {
		if d.Deployments == nil || d.Authorizer == nil || d.Requested == nil {
			return nil, httpx.Errorf(httpx.CodeDenied, "capability authorization unavailable")
		}
		ok, err := d.Deployments(r.Context(), actor.ID, appID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, httpx.Errorf(httpx.CodeDenied, "device deployment unavailable")
		}
		requested, platform, err := d.Requested(r.Context(), appID)
		if err != nil {
			return nil, err
		}
		if platform == "" {
			return nil, httpx.Errorf(httpx.CodeDenied, "device platform unavailable")
		}
		decision, err := d.Authorizer.Authorize(r.Context(), appID, actor.ID, platform, requested, method, 1)
		if err != nil {
			return nil, err
		}
		if !decision.Allowed {
			return nil, httpx.Errorf(httpx.CodeDenied, "job capability denied")
		}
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
