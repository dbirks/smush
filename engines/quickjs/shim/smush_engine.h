/*
 * smush_engine — the shared native QuickJS-NG host used by the Apple (Swift) and Android (JNI) clients.
 * It implements the guest<->host bridge of docs/ARCHITECTURE.md §6.1 on top of QuickJS-NG, with resource limits.
 * Thread model: every call on one SmushEngine must happen on the same thread (the app's serial JS queue).
 * No std/os modules, no module loader, no filesystem or network globals are ever installed.
 * Licensed Apache-2.0 (Smush). QuickJS-NG is MIT (engines/quickjs/VERSION).
 */
#ifndef SMUSH_ENGINE_H
#define SMUSH_ENGINE_H

#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef struct SmushEngine SmushEngine;

typedef struct SmushLimits {
    size_t memory_bytes;          /* JS heap limit: watch 16 MiB, phone 32 MiB */
    size_t stack_bytes;           /* 512 KiB */
    uint32_t slice_ms;            /* max synchronous run per eval/deliver/drain call: 100 ms (startup eval: 2000) */
    uint32_t max_pending_timers;  /* 256 */
    size_t max_message_bytes;     /* 1 MiB, both directions */
} SmushLimits;

/* Callbacks into the platform host. `ctx` is the opaque pointer passed to smush_engine_new. */
typedef struct SmushHostCallbacks {
    /* Guest posted a message (UTF-8 JSON, NUL-terminated, len excludes NUL). Copy it; the buffer is freed after return. */
    void (*post)(void *ctx, const char *json, size_t len);
    /* Current wall-clock time in ms since epoch (tests pass a fake clock). */
    double (*now_ms)(void *ctx);
    /* Ask the host to call smush_engine_fire_timer(engine, timer_id) after delay_ms (on the JS thread). */
    void (*schedule_timer)(void *ctx, uint32_t timer_id, double delay_ms);
    /* Cancel a previously scheduled timer (best effort). */
    void (*cancel_timer)(void *ctx, uint32_t timer_id);
} SmushHostCallbacks;

typedef enum SmushStatus {
    SMUSH_OK = 0,
    SMUSH_ERR_EXCEPTION = 1,   /* JS threw; smush_engine_last_error has message */
    SMUSH_ERR_INTERRUPTED = 2, /* exceeded slice_ms (infinite loop) — engine is now unusable, dispose it */
    SMUSH_ERR_OOM = 3,         /* memory limit hit — engine is now unusable */
    SMUSH_ERR_TOO_LARGE = 4,   /* message exceeds max_message_bytes */
    SMUSH_ERR_INVALID = 5,     /* invalid argument / not UTF-8 / engine disposed */
    SMUSH_ERR_QUOTA = 6        /* too many pending timers */
} SmushStatus;

/* Default limits for a profile: "watch" or "phone" (anything else = phone). */
SmushLimits smush_engine_default_limits(const char *profile);

/* Create an engine (own JSRuntime + JSContext) and install the host globals: __smushHost.post, __smushHost.now,
 * setTimeout/clearTimeout (bounded), console.{log,info,warn,error,debug} (→ post {"type":"log",...}),
 * TextEncoder/TextDecoder are NOT provided in v1. Returns NULL on allocation failure. */
SmushEngine *smush_engine_new(const SmushLimits *limits, const SmushHostCallbacks *cb, void *ctx);

/* Evaluate a bundle (classic script, IIFE) with filename for stack traces. Then drains pending jobs. */
SmushStatus smush_engine_eval(SmushEngine *e, const char *source, size_t len, const char *filename);

/* Start the app: calls globalThis.__smushGuest.start() if present (installed by @smush/runtime's bundle prologue),
 * then drains jobs. */
SmushStatus smush_engine_start(SmushEngine *e);

/* Deliver a host->guest message: calls globalThis.__smushGuest.receive(json), then drains jobs. */
SmushStatus smush_engine_deliver(SmushEngine *e, const char *json, size_t len);

/* Fire a timer previously requested via schedule_timer (ignored if cleared), then drain jobs. */
SmushStatus smush_engine_fire_timer(SmushEngine *e, uint32_t timer_id);

/* Run pending promise jobs until none remain or slice_ms elapses. */
SmushStatus smush_engine_drain(SmushEngine *e);

/* Last error message (UTF-8, owned by the engine, valid until the next call). Empty string if none. */
const char *smush_engine_last_error(SmushEngine *e);

/* Memory currently used by the JS heap in bytes (for diagnostics/budgets). */
size_t smush_engine_memory_used(SmushEngine *e);

/* Dispose runtime and context; cancels all timers via cancel_timer. Safe to call with NULL. */
void smush_engine_free(SmushEngine *e);

#ifdef __cplusplus
}
#endif
#endif /* SMUSH_ENGINE_H */
