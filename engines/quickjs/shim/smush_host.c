/*
 * smush_host.c — the host globals the guest sees: __smushHost, setTimeout/clearTimeout, console.
 * See smush_engine.h for the public API; README.md documents the build contract.
 * Licensed Apache-2.0 (Smush). QuickJS-NG is MIT (engines/quickjs/VERSION).
 */
#include "smush_internal.h"

/* console method -> level, index by the C function magic */
static const char *const kConsoleLevels[5] = { "info", "info", "warn", "error", "debug" };
static const char *const kConsoleNames[5] = { "log", "info", "warn", "error", "debug" };

/* ------------------------------------------------------------------ host globals */

JSValue sm_host_post(JSContext *ctx, JSValueConst this_val, int argc, JSValueConst *argv)
{
    SmushEngine *e = (SmushEngine *)JS_GetContextOpaque(ctx);
    const char *s;
    size_t len = 0;
    int bad = 0;

    (void)this_val;
    if (!e || e->dead || argc < 1)
        return JS_ThrowTypeError(ctx, "__smushHost.post: unavailable");
    if (!JS_IsString(argv[0]))
        return JS_ThrowTypeError(ctx, "__smushHost.post: argument must be a string");
    s = JS_ToCStringLen(ctx, &len, argv[0]);
    if (!s)
        return JS_EXCEPTION;
    if (len > e->lim.max_message_bytes) {
        JS_ThrowRangeError(ctx, "__smushHost.post: message too large (%zu > %zu bytes)", len,
                           e->lim.max_message_bytes);
        bad = 1;
    } else if (!sm_utf8_ok(s, len)) {
        JS_ThrowTypeError(ctx, "__smushHost.post: message must be UTF-8 without embedded NUL");
        bad = 1;
    } else {
        sm_post_raw(e, s, len);
    }
    JS_FreeCString(ctx, s);
    return bad ? JS_EXCEPTION : JS_UNDEFINED;
}

JSValue sm_host_now(JSContext *ctx, JSValueConst this_val, int argc, JSValueConst *argv)
{
    SmushEngine *e = (SmushEngine *)JS_GetContextOpaque(ctx);

    (void)this_val;
    (void)argc;
    (void)argv;
    if (!e || e->dead)
        return JS_ThrowInternalError(ctx, "engine not usable");
    return JS_NewFloat64(ctx, sm_host_now_ms(e));
}

/* console.log/info/warn/error/debug: String() each argument, join with " ", truncate to 4096 UTF-8
 * bytes, post {"type":"log","level":<level>,"message":<text>}. Never throws, never blocks. */
JSValue sm_host_console(JSContext *ctx, JSValueConst this_val, int argc, JSValueConst *argv, int magic)
{
    SmushEngine *e = (SmushEngine *)JS_GetContextOpaque(ctx);
    const char *level = kConsoleLevels[magic % 5];
    char *buf;
    size_t used = 0;
    int i;

    (void)this_val;
    if (!e || e->dead)
        return JS_UNDEFINED;
    buf = (char *)malloc(SMUSH_LOG_CAP + 64);
    if (!buf)
        return JS_UNDEFINED;
    buf[0] = '\0';
    for (i = 0; i < argc && used < SMUSH_LOG_CAP; i++) {
        const char *s;
        size_t n, sl;

        if (i > 0) {
            buf[used++] = ' ';
            buf[used] = '\0';
        }
        s = JS_ToCString(ctx, argv[i]);
        if (!s) { /* the argument's toString() threw: drop it, keep logging */
            JS_FreeValue(ctx, JS_GetException(ctx));
            continue;
        }
        sl = strlen(s);
        n = SMUSH_LOG_CAP - used;
        if (sl > n)
            sl = sm_utf8_prefix(s, sl, n);
        memcpy(buf + used, s, sl);
        used += sl;
        buf[used] = '\0';
        JS_FreeCString(ctx, s);
    }
    sm_post_log(e, level, buf);
    free(buf);
    return JS_UNDEFINED;
}

/* ------------------------------------------------------------------ timers */

int sm_timer_find(SmushEngine *e, uint32_t id)
{
    int i;

    if (id == 0)
        return -1;
    for (i = 0; i < (int)e->lim.max_pending_timers; i++)
        if (e->timers[i].id == id)
            return i;
    return -1;
}

static int sm_timer_alloc(SmushEngine *e)
{
    int i;

    for (i = 0; i < (int)e->lim.max_pending_timers; i++)
        if (e->timers[i].id == 0)
            return i;
    return -1;
}

static void sm_timer_release(JSContext *ctx, SmTimer *t)
{
    int i;

    JS_FreeValue(ctx, t->fn);
    for (i = 0; i < t->nargs; i++)
        JS_FreeValue(ctx, t->args[i]);
    free(t->args);
    t->args = NULL;
    t->nargs = 0;
    t->fn = JS_UNDEFINED;
    t->id = 0;
}

/* setTimeout(fn, ms, ...args) -> uint32 id (from 1). Throws RangeError at max_pending_timers. */
/* Take ownership of a timer slot: the slot is emptied and the pending count drops. */
void sm_timer_take(SmushEngine *e, int idx, JSValue *fn, JSValue **args, int *nargs)
{
    SmTimer *t = &e->timers[idx];

    *fn = t->fn;
    *args = t->args;
    *nargs = t->nargs;
    t->fn = JS_UNDEFINED;
    t->args = NULL;
    t->nargs = 0;
    t->id = 0;
    e->ntimers--;
}

JSValue sm_host_set_timeout(JSContext *ctx, JSValueConst this_val, int argc, JSValueConst *argv)
{
    SmushEngine *e = (SmushEngine *)JS_GetContextOpaque(ctx);
    double delay = 0.0;
    SmTimer *t;
    uint32_t id;
    int slot, i;

    (void)this_val;
    if (!e || e->dead)
        return JS_ThrowInternalError(ctx, "engine not usable");
    if (argc < 1 || !JS_IsFunction(ctx, argv[0]))
        return JS_ThrowTypeError(ctx, "setTimeout: callback must be a function");
    if ((uint32_t)e->ntimers >= (uint32_t)e->lim.max_pending_timers)
        return JS_ThrowRangeError(ctx, "setTimeout: too many pending timers (max %u)",
                                  (unsigned)e->lim.max_pending_timers);
    if (argc > 1 && JS_ToFloat64(ctx, &delay, argv[1]) != 0) {
        JS_FreeValue(ctx, JS_GetException(ctx));
        delay = 0.0;
    }
    if (!(delay >= 0.0))
        delay = 0.0; /* NaN / negative */
    slot = sm_timer_alloc(e);
    if (slot < 0)
        return JS_ThrowRangeError(ctx, "setTimeout: timer table full");
    do {
        if (e->next_id == 0 || e->next_id == UINT32_MAX)
            e->next_id = 1;
        id = e->next_id++;
    } while (sm_timer_find(e, id) >= 0);

    t = &e->timers[slot];
    memset(t, 0, sizeof *t);
    t->id = id;
    t->fn = JS_DupValue(ctx, argv[0]);
    t->nargs = argc > 2 ? argc - 2 : 0;
    if (t->nargs > 0) {
        t->args = (JSValue *)malloc(sizeof(JSValue) * (size_t)t->nargs);
        if (!t->args) {
            t->nargs = 0;
            sm_timer_release(ctx, t);
            return JS_ThrowOutOfMemory(ctx);
        }
        for (i = 0; i < t->nargs; i++)
            t->args[i] = JS_DupValue(ctx, argv[2 + i]);
    }
    e->ntimers++;
    if (e->cb.schedule_timer)
        e->cb.schedule_timer(e->host, id, delay);
    return JS_NewUint32(ctx, id);
}

JSValue sm_host_clear_timeout(JSContext *ctx, JSValueConst this_val, int argc, JSValueConst *argv)
{
    SmushEngine *e = (SmushEngine *)JS_GetContextOpaque(ctx);
    uint32_t id = 0;
    int idx;

    (void)this_val;
    if (!e || e->dead || argc < 1)
        return JS_UNDEFINED;
    if (JS_ToUint32(ctx, &id, argv[0]) != 0) {
        JS_FreeValue(ctx, JS_GetException(ctx));
        return JS_UNDEFINED;
    }
    idx = sm_timer_find(e, id);
    if (idx < 0)
        return JS_UNDEFINED;
    sm_timer_release(ctx, &e->timers[idx]);
    e->ntimers--;
    if (e->cb.cancel_timer)
        e->cb.cancel_timer(e->host, id);
    return JS_UNDEFINED;
}

void sm_cancel_all_timers(SmushEngine *e)
{
    int i;

    for (i = 0; i < (int)e->lim.max_pending_timers; i++) {
        if (e->timers[i].id == 0)
            continue;
        if (e->cb.cancel_timer)
            e->cb.cancel_timer(e->host, e->timers[i].id);
        sm_timer_release(e->ctx, &e->timers[i]);
    }
    e->ntimers = 0;
}

static const char *const kForbiddenGlobals[] = { "print",   "std",     "os",         "scriptArgs", "gc",
                                                 "navigator", "atob",   "btoa",       "escape",     "unescape",
                                                 "performance", "require", "fetch", "XMLHttpRequest", "process",
                                                 "module",  "exports", "Buffer",     NULL };

int sm_install_host(SmushEngine *e)
{
    JSContext *ctx = e->ctx;
    const char *const *name;
    JSValue global, host, console, tmp;
    int i;

    JS_SetContextOpaque(ctx, e);
    global = JS_GetGlobalObject(ctx);

    /* __smushHost: non-writable and non-configurable, so guest code cannot replace the bridge. */
    host = JS_NewObject(ctx);
    tmp = JS_NewCFunction(ctx, sm_host_post, "post", 1);
    if (JS_IsException(tmp))
        goto fail;
    JS_SetPropertyStr(ctx, host, "post", tmp);
    tmp = JS_NewCFunction(ctx, sm_host_now, "now", 0);
    if (JS_IsException(tmp))
        goto fail;
    JS_SetPropertyStr(ctx, host, "now", tmp);
    if (JS_DefinePropertyValueStr(ctx, global, "__smushHost", host, JS_PROP_THROW) < 0)
        goto fail;

    tmp = JS_NewCFunction(ctx, sm_host_set_timeout, "setTimeout", 2);
    if (JS_IsException(tmp))
        goto fail;
    if (JS_SetPropertyStr(ctx, global, "setTimeout", tmp) < 0)
        goto fail;
    tmp = JS_NewCFunction(ctx, sm_host_clear_timeout, "clearTimeout", 1);
    if (JS_IsException(tmp))
        goto fail;
    if (JS_SetPropertyStr(ctx, global, "clearTimeout", tmp) < 0)
        goto fail;

    console = JS_NewObject(ctx);
    for (i = 0; i < 5; i++) {
        tmp = JS_NewCFunctionMagic(ctx, sm_host_console, kConsoleNames[i], 0, JS_CFUNC_generic_magic, i);
        if (JS_IsException(tmp))
            goto fail;
        if (JS_SetPropertyStr(ctx, console, kConsoleNames[i], tmp) < 0)
            goto fail;
    }
    if (JS_DefinePropertyValueStr(ctx, global, "console", console, JS_PROP_C_W_E | JS_PROP_THROW) < 0)
        goto fail;

    tmp = JS_GetPropertyStr(ctx, global, "JSON");
    if (JS_IsException(tmp))
        goto fail;
    e->stringify = JS_GetPropertyStr(ctx, tmp, "stringify");
    JS_FreeValue(ctx, tmp);
    if (!JS_IsFunction(ctx, e->stringify)) {
        sm_set_err(e, "Error: JSON.stringify unavailable");
        goto fail;
    }

    for (name = kForbiddenGlobals; *name; name++) {
        JSAtom atom = JS_NewAtom(ctx, *name);

        if (atom != JS_ATOM_NULL) {
            JS_DeleteProperty(ctx, global, atom, 0);
            JS_FreeAtom(ctx, atom);
        }
    }
    JS_FreeValue(ctx, global);
    return 0;
fail:
    JS_FreeValue(ctx, global);
    return -1;
}

