/*
 * smush_util.c — clock, error formatting, UTF-8 validation and message posting for the shim.
 * See smush_engine.h for the public API; README.md documents the build contract.
 * Licensed Apache-2.0 (Smush). QuickJS-NG is MIT (engines/quickjs/VERSION).
 */
#include "smush_internal.h"

/* ------------------------------------------------------------------ clock */

/* Slice deadlines always use the process monotonic clock: the guest-visible clock (cb.now_ms) may be
 * frozen in tests, and a deadline still has to expire inside a tight JS loop (AC-07). */
double sm_mono_ms(void)
{
    struct timespec ts;

    if (clock_gettime(CLOCK_MONOTONIC, &ts) != 0)
        return 0.0;
    return (double)ts.tv_sec * 1000.0 + (double)ts.tv_nsec / 1e6;
}

double sm_host_now_ms(SmushEngine *e)
{
    return e->cb.now_ms ? e->cb.now_ms(e->host) : sm_mono_ms();
}

/* ------------------------------------------------------------------ errors */

void sm_clear_err(SmushEngine *e)
{
    e->err[0] = '\0';
}

void sm_set_err(SmushEngine *e, const char *fmt, ...)
{
    char buf[SMUSH_ERR_CAP + 128];
    va_list ap;
    size_t n;

    va_start(ap, fmt);
    vsnprintf(buf, sizeof buf, fmt, ap);
    va_end(ap);
    n = strlen(buf);
    if (n > SMUSH_ERR_CAP)
        n = SMUSH_ERR_CAP;
    memcpy(e->err, buf, n);
    e->err[n] = '\0';
}

/* Read a string property into out (truncated); `dflt` fills out when the property is absent/empty. */
static void sm_get_str_prop(JSContext *ctx, JSValueConst obj, const char *prop, char *out, size_t out_cap,
                         const char *dflt)
{
    JSValue v = JS_GetPropertyStr(ctx, obj, prop);
    const char *s = NULL;

    snprintf(out, out_cap, "%s", dflt ? dflt : "");
    if (!JS_IsUndefined(v) && !JS_IsNull(v)) {
        s = JS_ToCString(ctx, v);
        if (s)
            snprintf(out, out_cap, "%s", s);
    }
    if (s)
        JS_FreeCString(ctx, s);
    JS_FreeValue(ctx, v);
}

/* Consume the pending exception, format "<name>: <message>\n<stack>" into last_error (4 KiB cap).
 * Returns SMUSH_ERR_OOM for QuickJS's out-of-memory InternalError, else SMUSH_ERR_EXCEPTION. */
SmushStatus sm_record_exception(SmushEngine *e)
{
    JSContext *ctx = e->ctx;
    JSValue exc = JS_GetException(ctx);
    char name[64], msg[SMUSH_TEXT_CAP], stack[SMUSH_TEXT_CAP];
    char *full;
    SmushStatus st = SMUSH_ERR_EXCEPTION;

    name[0] = msg[0] = stack[0] = '\0';
    if (JS_IsError(exc)) {
        sm_get_str_prop(ctx, exc, "name", name, sizeof name, "Error");
        sm_get_str_prop(ctx, exc, "message", msg, sizeof msg, "");
        sm_get_str_prop(ctx, exc, "stack", stack, sizeof stack, "");
    } else {
        const char *s;

        snprintf(name, sizeof name, "Error");
        s = JS_ToCString(ctx, exc);
        snprintf(msg, sizeof msg, "%s", s ? s : "exception");
        if (s)
            JS_FreeCString(ctx, s);
    }
    if (strcmp(name, "InternalError") == 0 && strncmp(msg, "out of memory", 13) == 0)
        st = SMUSH_ERR_OOM;

    full = (char *)malloc(SMUSH_ERR_CAP * 2);
    if (full) {
        if (stack[0])
            snprintf(full, SMUSH_ERR_CAP * 2, "%.60s: %.3500s\n%.3500s", name, msg, stack);
        else
            snprintf(full, SMUSH_ERR_CAP * 2, "%.60s: %.3500s", name, msg);
        snprintf(e->err, SMUSH_ERR_CAP + 1, "%s", full); /* truncated to 4 KiB */
        free(full);
    } else {
        sm_set_err(e, "%s: %s", name, msg);
    }
    if (st == SMUSH_ERR_OOM)
        e->dead = 1;
    JS_FreeValue(ctx, exc);
    return st;
}

/* ------------------------------------------------------------------ utf-8 */

/* Strict UTF-8 validation; embedded NUL is rejected. */
int sm_utf8_ok(const char *s, size_t len)
{
    size_t i = 0;

    while (i < len) {
        unsigned char c = (unsigned char)s[i];
        size_t need;
        unsigned cp;
        size_t k;

        if (c == 0)
            return 0;
        if (c < 0x80) {
            i++;
            continue;
        }
        if (c >= 0xc2 && c <= 0xdf) {
            need = 1;
            cp = c & 0x1fu;
        } else if (c >= 0xe0 && c <= 0xef) {
            need = 2;
            cp = c & 0x0fu;
        } else if (c >= 0xf0 && c <= 0xf4) {
            need = 3;
            cp = c & 0x07u;
        } else {
            return 0;
        }
        if (i + need >= len)
            return 0;
        for (k = 1; k <= need; k++) {
            unsigned char cc = (unsigned char)s[i + k];
            if (cc < 0x80 || cc > 0xbf)
                return 0;
            cp = (cp << 6) | (cc & 0x3fu);
        }
        if ((need == 1 && cp < 0x80) || (need == 2 && cp < 0x800) || (need == 3 && cp < 0x10000))
            return 0;
        if (cp > 0x10ffffu || (cp >= 0xd800u && cp <= 0xdfffu))
            return 0;
        i += need + 1;
    }
    return 1;
}

/* Length of the longest complete UTF-8 prefix of s within the first max bytes. */
size_t sm_utf8_prefix(const char *s, size_t len, size_t max)
{
    size_t i = 0, good = 0;

    if (max < len)
        len = max;
    while (i < len) {
        unsigned char c = (unsigned char)s[i];
        size_t need;

        if (c < 0x80)
            need = 0;
        else if ((c & 0xe0) == 0xc0)
            need = 1;
        else if ((c & 0xf0) == 0xe0)
            need = 2;
        else if ((c & 0xf8) == 0xf0)
            need = 3;
        else
            break;
        if (i + need >= len)
            break;
        i += need + 1;
        good = i;
    }
    return good;
}

/* ------------------------------------------------------------------ posting */

void sm_post_raw(SmushEngine *e, const char *json, size_t len)
{
    char *copy;

    if (!e->cb.post || len > e->lim.max_message_bytes)
        return;
    copy = (char *)malloc(len + 1);
    if (!copy)
        return;
    memcpy(copy, json, len);
    copy[len] = '\0';
    e->cb.post(e->host, copy, len);
    free(copy);
}

/* JSON.stringify(val), post the result, consume val. Oversized or unserialisable values are dropped. */
static void sm_post_value(SmushEngine *e, JSValue val)
{
    JSContext *ctx = e->ctx;
    JSValue s;
    const char *p;
    size_t len = 0;

    s = JS_Call(ctx, e->stringify, JS_UNDEFINED, 1, &val);
    JS_FreeValue(ctx, val);
    if (JS_IsException(s)) {
        JS_FreeValue(ctx, JS_GetException(ctx));
        return;
    }
    p = JS_ToCStringLen(ctx, &len, s);
    if (p) {
        sm_post_raw(e, p, len);
        JS_FreeCString(ctx, p);
    }
    JS_FreeValue(ctx, s);
}

void sm_post_log(SmushEngine *e, const char *level, const char *text)
{
    JSContext *ctx = e->ctx;
    JSValue obj = JS_NewObject(ctx);

    if (JS_IsException(obj))
        return;
    JS_SetPropertyStr(ctx, obj, "type", JS_NewString(ctx, "log"));
    JS_SetPropertyStr(ctx, obj, "level", JS_NewString(ctx, level));
    JS_SetPropertyStr(ctx, obj, "message", JS_NewString(ctx, text ? text : ""));
    sm_post_value(e, obj);
}

