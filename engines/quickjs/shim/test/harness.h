/*
 * harness.h — shared declarations for the C test harness (fake host in harness_host.c, cases in harness.c).
 * Licensed Apache-2.0 (Smush).
 */
#ifndef SMUSH_HARNESS_H
#define SMUSH_HARNESS_H

#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "smush_engine.h"
#include "smush_engine_extra.h"

#define MAX_MSGS      64
#define MAX_SCHED     1024
#define MAX_MSG_PRINT 200

typedef struct {
    char *json;
    size_t len;
} Msg;

typedef struct {
    uint32_t id;
    double at; /* fake ms when it must fire */
} Sched;

typedef struct {
    Msg msgs[MAX_MSGS];
    int nmsgs;
    Sched sched[MAX_SCHED];
    int nsched;
    double now;    /* fake wall clock, ms since epoch */
    int cancelled; /* cancel_timer calls seen */
} Host;

void case_sdk_counter(void);
extern Host host;
extern int g_fails; /* failures in the running case */
extern int g_cases;
extern int g_total_fails;
extern const char *g_fixture_dir;
extern const char *g_protocol_ui_dir;
extern SmushHostCallbacks host_callbacks;

#define EXPECT(cond, ...)                                                                                    \
    do {                                                                                                     \
        if (!(cond)) {                                                                                       \
            g_fails++;                                                                                       \
            printf("  FAIL %s:%d: ", __FILE__, __LINE__);                                                    \
            printf(__VA_ARGS__);                                                                             \
            printf("\n");                                                                                    \
        }                                                                                                    \
    } while (0)

/* harness_host.c — fake host, checks and helpers */
void host_reset(Host *h);
int host_scheduled(const Host *h, uint32_t id);
int host_fire_next(Host *h, SmushEngine *e, SmushStatus *status);
const char *status_name(SmushStatus st);
int msg_count_starting(const Host *h, const char *prefix);
int msg_index_containing(const Host *h, const char *needle);
int any_msg_contains(const Host *h, const char *needle);
const char *last_msg(const Host *h);
void dump_msgs(const Host *h);
void run_case(const char *name, void (*fn)(void));
double wall_ms(void);
char *read_file(const char *path, size_t *out_len);
int has_embedded_nul(const char *s, size_t len);
char *fixture_path(const char *name);
SmushEngine *eval_fixture(const char *file, const SmushLimits *lim, SmushStatus expect);
void expect_dead(SmushEngine *e);
SmushLimits limits_for(const char *profile);
SmushStatus deliver_str(SmushEngine *e, const char *json);

#endif /* SMUSH_HARNESS_H */
