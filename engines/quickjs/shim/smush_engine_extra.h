/*
 * smush_engine_extra.h — the two functions the shim adds to the pinned smush_engine.h contract.
 * Existing signatures are untouched; include this header (after smush_engine.h) from the Swift/JNI hosts
 * when you need them. Reported in README.md.
 * Licensed Apache-2.0 (Smush).
 */
#ifndef SMUSH_ENGINE_EXTRA_H
#define SMUSH_ENGINE_EXTRA_H

#include "smush_engine.h"

#ifdef __cplusplus
extern "C" {
#endif

/* Override the synchronous slice used by later entry points; 0 restores limits.slice_ms. Hosts use this to
 * give the startup bundle eval the longer 2000 ms budget (docs/ARCHITECTURE.md §6.1) and the 100 ms budget
 * to everything after it. */
void smush_engine_set_slice_ms(SmushEngine *e, uint32_t slice_ms);

/* Timers still pending (not yet fired, not cleared), for host diagnostics and conformance tests. */
uint32_t smush_engine_pending_timers(SmushEngine *e);

#ifdef __cplusplus
}
#endif
#endif /* SMUSH_ENGINE_EXTRA_H */
