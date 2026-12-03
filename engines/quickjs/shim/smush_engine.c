/*
 * smush_engine.c — shared native QuickJS-NG host shim: lifecycle, slice deadlines and the entry points
 * of smush_engine.h (docs/ARCHITECTURE.md §6.1, §11; R-01, R-04, AC-07, AC-30).
 *
 * Compile WITHOUT QJS_BUILD_LIBC: every libc/CLI part of the amalgamation (js_std_*, js_init_module_std/os,
 * posix helpers) sits inside `#ifdef QJS_BUILD_LIBC`, so leaving that macro undefined excludes it. See README.
 * Host globals and the timer table live in smush_host.c; posting/error/UTF-8 helpers in smush_util.c.
 *
 * Licensed Apache-2.0 (Smush). QuickJS-NG is MIT (engines/quickjs/VERSION).
 */
#include "smush_internal.h"
#include "smush_engine_extra.h"

const char *smush_engine_last_error(SmushEngine *e)
{
    return e ? e->err : "";
}


/* ------------------------------------------------------------------ call plumbing */

static int on_interrupt(JSContext *ctx, void *opaque)
{
    SmushEngine *e = (SmushEngine *)opaque;

    (void)ctx;
    if (e->deadline <= 0.0 || sm_mono_ms() < e->deadline)
        return 0;
    e->interrupted = 1;
    return 1;
}

static void on_rejection(JSContext *ctx, JSValueConst promise, JSValueConst reason, bool is_handled,
                         void *opaque)
{
    SmushEngine *e = (SmushEngine *)opaque;
    const char *s;

    (void)promise;
    if (e->dead || is_handled)
        return;
    s = JS_ToCString(ctx, reason);
    sm_post_log(e, "error", s ? s : "unhandled rejection");
    if (s)
        JS_FreeCString(ctx, s);
}

/* Prepare an entry point: liveness, error reset, slice deadline. */
static SmushStatus enter(SmushEngine *e, uint32_t slice_ms)
{
    if (!e || !e->rt || !e->ctx)
        return SMUSH_ERR_INVALID;
    if (e->dead) {
        sm_set_err(e, "Error: engine is not usable after a fatal error (dispose and recreate)");
        return SMUSH_ERR_INVALID;
    }
    sm_clear_err(e);
    e->interrupted = 0;
    e->deadline = (slice_ms == SMUSH_NO_SLICE) ? 0.0 : sm_mono_ms() + (double)slice_ms;
    JS_UpdateStackTop(e->rt); /* the caller's stack depth may differ between entry points */
    return SMUSH_OK;
}

static void mark_interrupted(SmushEngine *e)
{
    e->dead = 1;
    sm_set_err(e, "InternalError: interrupted: slice_ms=%u exceeded", (unsigned)e->slice_ms);
}

/* Consume a pending exception and map it to a status (an interrupt always wins). */
static SmushStatus pending_status(SmushEngine *e)
{
    SmushStatus st = sm_record_exception(e);

    if (e->interrupted) {
        mark_interrupted(e);
        return SMUSH_ERR_INTERRUPTED;
    }
    return st;
}

/* Map a JS call result onto a status; consumes ret. */
static SmushStatus check_result(SmushEngine *e, JSValue ret)
{
    if (JS_IsException(ret))
        return pending_status(e);
    JS_FreeValue(e->ctx, ret);
    return SMUSH_OK;
}

/* Run pending jobs until none remain or the deadline passes. stop_on_error: report the first job
 * exception instead of continuing (used by the implicit drain of eval/start/deliver/fire_timer). */
static SmushStatus drain_jobs(SmushEngine *e, int stop_on_error)
{
    SmushStatus first = SMUSH_OK;

    for (;;) {
        JSContext *jctx = NULL;
        SmushStatus st;
        int r;

        if (e->interrupted)
            break;
        r = JS_ExecutePendingJob(e->rt, &jctx);
        if (r == 0)
            break;
        if (r < 0) {
            st = pending_status(e);
            if (st == SMUSH_ERR_OOM || e->interrupted)
                break;
            if (first == SMUSH_OK)
                first = st;
            if (stop_on_error)
                break;
        }
    }
    if (e->interrupted) {
        mark_interrupted(e);
        return SMUSH_ERR_INTERRUPTED;
    }
    return first;
}

/* Call fn(this_obj, argv) then drain jobs. Consumes fn and this_obj; argv borrowed. */
static SmushStatus call_and_drain(SmushEngine *e, JSValue fn, JSValue this_obj, int argc, JSValueConst *argv)
{
    SmushStatus st;

    if (JS_IsException(fn)) {
        JS_FreeValue(e->ctx, this_obj);
        return pending_status(e);
    }
    st = check_result(e, JS_Call(e->ctx, fn, this_obj, argc, argv));
    JS_FreeValue(e->ctx, fn);
    JS_FreeValue(e->ctx, this_obj);
    if (st != SMUSH_OK)
        return st;
    return drain_jobs(e, 1);
}

/* Look up globalThis.__smushGuest fresh on every call (a guest may be reinstalled between calls). */
static SmushStatus get_guest_method(SmushEngine *e, const char *method, JSValue *out_guest, JSValue *out_fn)
{
    JSContext *ctx = e->ctx;
    JSValue global = JS_GetGlobalObject(ctx);
    JSValue guest, fn;

    *out_guest = JS_UNDEFINED;
    *out_fn = JS_UNDEFINED;
    guest = JS_GetPropertyStr(ctx, global, "__smushGuest");
    if (JS_IsException(guest)) {
        JS_FreeValue(ctx, global);
        return check_result(e, guest);
    }
    if (JS_IsUndefined(guest) || JS_IsNull(guest)) {
        sm_set_err(e, "Error: globalThis.__smushGuest is not installed");
        JS_FreeValue(ctx, guest);
        JS_FreeValue(ctx, global);
        return SMUSH_ERR_INVALID;
    }
    fn = JS_GetPropertyStr(ctx, guest, method);
    if (!JS_IsFunction(ctx, fn)) {
        JS_FreeValue(ctx, fn);
        JS_FreeValue(ctx, guest);
        JS_FreeValue(ctx, global);
        sm_set_err(e, "Error: __smushGuest.%s is not a function", method);
        return SMUSH_ERR_INVALID;
    }
    JS_FreeValue(ctx, global);
    *out_guest = guest;
    *out_fn = fn;
    return SMUSH_OK;
}

SmushLimits smush_engine_default_limits(const char *profile)
{
    SmushLimits l;
    int watch = profile && strcmp(profile, "watch") == 0;

    l.memory_bytes = watch ? (size_t)16 * 1024 * 1024 : (size_t)32 * 1024 * 1024;
    l.stack_bytes = 512 * 1024;
    l.slice_ms = 100;
    l.max_pending_timers = 256;
    l.max_message_bytes = 1024 * 1024;
    return l;
}

/* Must never be reachable as a global, whatever the engine build provides (AC-07). */
SmushEngine *smush_engine_new(const SmushLimits *limits, const SmushHostCallbacks *cb, void *ctx)
{
    SmushEngine *e;
    SmushLimits lim;

    if (!cb || !cb->post || !cb->now_ms || !cb->schedule_timer)
        return NULL;
    lim = limits ? *limits : smush_engine_default_limits("phone");
    if (lim.memory_bytes < 1024 * 1024)
        lim.memory_bytes = 1024 * 1024; /* QuickJS cannot initialise in less */
    if (lim.stack_bytes < 64 * 1024)
        lim.stack_bytes = 64 * 1024;
    if (lim.slice_ms == 0)
        lim.slice_ms = 100;
    if (lim.max_pending_timers < 1)
        lim.max_pending_timers = 1;
    if (lim.max_message_bytes < 64)
        lim.max_message_bytes = 64;

    e = (SmushEngine *)calloc(1, sizeof *e);
    if (!e)
        return NULL;
    e->lim = lim;
    e->cb = *cb;
    e->host = ctx;
    e->slice_ms = lim.slice_ms;
    e->next_id = 1;
    e->stringify = JS_UNDEFINED;
    e->timers = (SmTimer *)calloc(lim.max_pending_timers, sizeof(SmTimer));
    if (!e->timers)
        goto oom;
    e->rt = JS_NewRuntime();
    if (!e->rt)
        goto oom;
    JS_SetMemoryLimit(e->rt, lim.memory_bytes);
    JS_SetMaxStackSize(e->rt, lim.stack_bytes);
    JS_SetCanBlock(e->rt, false); /* Atomics.wait must never block the JS thread */
    JS_SetInterruptHandler(e->rt, on_interrupt, e);
    JS_SetHostPromiseRejectionTracker(e->rt, on_rejection, e);
    e->ctx = JS_NewContext(e->rt);
    if (!e->ctx)
        goto oom;
    JS_UpdateStackTop(e->rt);
    if (sm_install_host(e) != 0)
        goto oom;
    return e;
oom:
    if (e->ctx)
        JS_FreeContext(e->ctx);
    if (e->rt)
        JS_FreeRuntime(e->rt);
    free(e->timers);
    free(e);
    return NULL;
}

/* See smush_engine_extra.h: slice override so the host can give the startup eval the 2000 ms budget. */
void smush_engine_set_slice_ms(SmushEngine *e, uint32_t slice_ms)
{
    if (!e)
        return;
    e->slice_ms = slice_ms ? slice_ms : e->lim.slice_ms;
}

/* See smush_engine_extra.h: pending timer count for host diagnostics. */
uint32_t smush_engine_pending_timers(SmushEngine *e)
{
    return (e && e->ntimers > 0) ? (uint32_t)e->ntimers : 0;
}

size_t smush_engine_memory_used(SmushEngine *e)
{
    JSMemoryUsage mu;

    if (!e || !e->rt)
        return 0;
    memset(&mu, 0, sizeof mu);
    JS_ComputeMemoryUsage(e->rt, &mu);
    return (size_t)(mu.memory_used_size > 0 ? mu.memory_used_size : 0);
}

SmushStatus smush_engine_eval(SmushEngine *e, const char *source, size_t len, const char *filename)
{
    SmushStatus st;

    st = enter(e, e->slice_ms);
    if (st != SMUSH_OK)
        return st;
    if (!source) {
        sm_set_err(e, "Error: null bundle source");
        return SMUSH_ERR_INVALID;
    }
    if (len == 0)
        return SMUSH_OK;
    if (!sm_utf8_ok(source, len)) {
        sm_set_err(e, "Error: bundle is not valid UTF-8 or contains an embedded NUL");
        return SMUSH_ERR_INVALID;
    }
    /* JS_Eval requires source[len] == '\0'; callers (JNI byte arrays, Swift Data) do not guarantee it. */
    char *copy = malloc(len + 1);
    if (!copy) {
        sm_set_err(e, "InternalError: out of memory copying bundle");
        return SMUSH_ERR_OOM;
    }
    memcpy(copy, source, len);
    copy[len] = '\0';
    st = check_result(e, JS_Eval(e->ctx, copy, len, filename ? filename : "smush-bundle",
                                 JS_EVAL_TYPE_GLOBAL | JS_EVAL_FLAG_BACKTRACE_BARRIER));
    free(copy);
    if (st != SMUSH_OK)
        return st;
    return drain_jobs(e, 1); /* the header: eval then drains pending jobs */
}

SmushStatus smush_engine_start(SmushEngine *e)
{
    SmushStatus st;
    JSValue guest, fn;

    st = enter(e, e->slice_ms);
    if (st != SMUSH_OK)
        return st;
    st = get_guest_method(e, "start", &guest, &fn);
    if (st != SMUSH_OK)
        return st;
    st = call_and_drain(e, fn, guest, 0, NULL);
    return st;
}

SmushStatus smush_engine_deliver(SmushEngine *e, const char *json, size_t len)
{
    SmushStatus st;
    JSValue guest, fn, arg;

    st = enter(e, e->slice_ms);
    if (st != SMUSH_OK)
        return st;
    if (!json) {
        sm_set_err(e, "Error: null message");
        return SMUSH_ERR_INVALID;
    }
    if (len > e->lim.max_message_bytes) {
        sm_set_err(e, "Error: message too large (%zu > %zu bytes)", len, e->lim.max_message_bytes);
        return SMUSH_ERR_TOO_LARGE;
    }
    if (len == 0 || !sm_utf8_ok(json, len)) {
        sm_set_err(e, "Error: message must be non-empty valid UTF-8 without embedded NUL");
        return SMUSH_ERR_INVALID;
    }
    st = get_guest_method(e, "receive", &guest, &fn);
    if (st != SMUSH_OK)
        return st;
    arg = JS_NewStringLen(e->ctx, json, len);
    if (JS_IsException(arg)) {
        JS_FreeValue(e->ctx, guest);
        return check_result(e, arg);
    }
    st = call_and_drain(e, fn, guest, 1, &arg);
    JS_FreeValue(e->ctx, arg);
    return st;
}

SmushStatus smush_engine_fire_timer(SmushEngine *e, uint32_t timer_id)
{
    SmushStatus st;
    JSValue *args = NULL, fn = JS_UNDEFINED;
    int idx, nargs = 0;

    st = enter(e, e->slice_ms);
    if (st != SMUSH_OK)
        return st;
    idx = sm_timer_find(e, timer_id);
    if (idx < 0)
        return SMUSH_OK; /* cleared or unknown timers are ignored */
    sm_timer_take(e, idx, &fn, &args, &nargs);
    st = call_and_drain(e, fn, JS_UNDEFINED, nargs, args);
    if (args) {
        int i;
        for (i = 0; i < nargs; i++)
            JS_FreeValue(e->ctx, args[i]);
        free(args);
    }
    if (st == SMUSH_ERR_EXCEPTION)
        sm_post_log(e, "error", e->err); /* timer callbacks never abort the pump (AC-30) */
    return st;
}

SmushStatus smush_engine_drain(SmushEngine *e)
{
    SmushStatus st = enter(e, e->slice_ms);

    if (st != SMUSH_OK)
        return st;
    return drain_jobs(e, 0);
}

void smush_engine_free(SmushEngine *e)
{
    if (!e)
        return;
    if (e->ctx)
        sm_cancel_all_timers(e);
    if (!JS_IsUndefined(e->stringify) && e->ctx)
        JS_FreeValue(e->ctx, e->stringify);
    if (e->ctx) {
        JS_SetContextOpaque(e->ctx, NULL);
        JS_SetInterruptHandler(e->rt, NULL, NULL);
        JS_SetHostPromiseRejectionTracker(e->rt, NULL, NULL);
        JS_FreeContext(e->ctx);
        e->ctx = NULL;
    }
    if (e->rt) {
        JS_FreeRuntime(e->rt);
        e->rt = NULL;
    }
    free(e->timers);
    free(e);
}
