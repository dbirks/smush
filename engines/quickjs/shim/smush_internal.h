/*
 * smush_internal.h — private interface between the shim translation units (not a public API).
 * Licensed Apache-2.0 (Smush). QuickJS-NG is MIT (engines/quickjs/VERSION).
 */
#ifndef SMUSH_INTERNAL_H
#define SMUSH_INTERNAL_H

#include <inttypes.h>
#include <stdarg.h>
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

#include "quickjs.h"
#include "smush_engine.h"

#define SMUSH_ERR_CAP   4096      /* last_error byte cap */
#define SMUSH_LOG_CAP   4096      /* console message byte cap */
#define SMUSH_TEXT_CAP  8192      /* per-field text cap while formatting an error */
#define SMUSH_NO_SLICE  UINT32_MAX /* enter() argument meaning "no deadline" */

typedef struct {
    uint32_t id;   /* 0 = free slot */
    JSValue fn;    /* owned */
    JSValue *args; /* owned array of nargs, or NULL */
    int nargs;
} SmTimer;

struct SmushEngine {
    SmushLimits lim;
    SmushHostCallbacks cb;
    void *host;
    JSRuntime *rt;
    JSContext *ctx;
    int dead;        /* after interrupt/OOM every later call returns SMUSH_ERR_INVALID */
    int interrupted; /* set by the interrupt handler during the current call */
    uint32_t slice_ms;
    double deadline;  /* monotonic ms when the current call must be interrupted; <=0 = no deadline */
    uint32_t next_id; /* timer ids increment from 1 */
    SmTimer *timers;  /* capacity lim.max_pending_timers */
    int ntimers;      /* used slots */
    JSValue stringify; /* cached JSON.stringify */
    char err[SMUSH_ERR_CAP + 1];
};

/* smush_util.c — clock, errors, UTF-8, posting */
double sm_mono_ms(void);
double sm_host_now_ms(SmushEngine *e);
void sm_clear_err(SmushEngine *e);
void sm_set_err(SmushEngine *e, const char *fmt, ...);
/* Consume the pending exception into last_error; SMUSH_ERR_OOM for the engine's out-of-memory error. */
SmushStatus sm_record_exception(SmushEngine *e);
int sm_utf8_ok(const char *s, size_t len);                   /* strict UTF-8, no embedded NUL */
size_t sm_utf8_prefix(const char *s, size_t len, size_t max); /* longest complete UTF-8 prefix */
void sm_post_raw(SmushEngine *e, const char *json, size_t len);
void sm_post_log(SmushEngine *e, const char *level, const char *text);

/* smush_host.c — host globals, timer table */
JSValue sm_host_post(JSContext *ctx, JSValueConst this_val, int argc, JSValueConst *argv);
JSValue sm_host_now(JSContext *ctx, JSValueConst this_val, int argc, JSValueConst *argv);
JSValue sm_host_console(JSContext *ctx, JSValueConst this_val, int argc, JSValueConst *argv, int magic);
JSValue sm_host_set_timeout(JSContext *ctx, JSValueConst this_val, int argc, JSValueConst *argv);
JSValue sm_host_clear_timeout(JSContext *ctx, JSValueConst this_val, int argc, JSValueConst *argv);
int sm_timer_find(SmushEngine *e, uint32_t id);
/* Take ownership of a timer slot's callback and arguments (the slot is left empty). */
void sm_timer_take(SmushEngine *e, int idx, JSValue *fn, JSValue **args, int *nargs);
int sm_install_host(SmushEngine *e);
void sm_cancel_all_timers(SmushEngine *e);

#endif /* SMUSH_INTERNAL_H */
