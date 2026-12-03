/*
 * harness_host.c — fake host for the C test harness: captures posted messages, owns a fake clock and a
 * timer queue the harness fires manually, plus the shared check/helper plumbing.
 * Licensed Apache-2.0 (Smush).
 */
#define _POSIX_C_SOURCE 200809L

#include <dirent.h>
#include <sys/stat.h>
#include <time.h>

#include "harness.h"

Host host;
int g_fails;      /* failures in the running case */
int g_total_fails;
int g_cases;
const char *g_fixture_dir = "test/fixtures";
const char *g_protocol_ui_dir = "../../../protocol/fixtures/ui";

/* Host callbacks the engine is created with. */
static void cb_post(void *ctx, const char *json, size_t len);
static double cb_now_ms(void *ctx);
static void cb_schedule_timer(void *ctx, uint32_t id, double delay_ms);
static void cb_cancel_timer(void *ctx, uint32_t id);

SmushHostCallbacks host_callbacks = { cb_post, cb_now_ms, cb_schedule_timer, cb_cancel_timer };

static void cb_post(void *ctx, const char *json, size_t len)
{
    Host *h = (Host *)ctx;

    if (h->nmsgs >= MAX_MSGS) {
        fprintf(stderr, "harness: host post buffer overflow (%d messages)\n", h->nmsgs);
        abort();
    }
    h->msgs[h->nmsgs].json = (char *)malloc(len + 1);
    if (!h->msgs[h->nmsgs].json)
        abort();
    memcpy(h->msgs[h->nmsgs].json, json, len);
    h->msgs[h->nmsgs].json[len] = '\0';
    h->msgs[h->nmsgs].len = len;
    h->nmsgs++;
}

static double cb_now_ms(void *ctx)
{
    return ((Host *)ctx)->now;
}

static void cb_schedule_timer(void *ctx, uint32_t id, double delay_ms)
{
    Host *h = (Host *)ctx;

    if (h->nsched >= MAX_SCHED) {
        fprintf(stderr, "harness: too many scheduled timers\n");
        abort();
    }
    if (delay_ms < 0.0)
        delay_ms = 0.0;
    h->sched[h->nsched].id = id;
    h->sched[h->nsched].at = h->now + delay_ms;
    h->nsched++;
}

static void cb_cancel_timer(void *ctx, uint32_t id)
{
    Host *h = (Host *)ctx;
    int i;

    h->cancelled++;
    for (i = 0; i < h->nsched; i++) {
        if (h->sched[i].id == id) {
            h->sched[i] = h->sched[h->nsched - 1];
            h->nsched--;
            return;
        }
    }
}

void host_reset(Host *h)
{
    int i;

    for (i = 0; i < h->nmsgs; i++)
        free(h->msgs[i].json);
    memset(h, 0, sizeof *h);
    h->now = 1700000000000.0; /* fake epoch, ms */
}

int host_scheduled(const Host *h, uint32_t id)
{
    int i;

    for (i = 0; i < h->nsched; i++)
        if (h->sched[i].id == id)
            return 1;
    return 0;
}

/* Fire the earliest due timer (ties broken by timer id); advances the fake clock. -1 when idle. */
int host_fire_next(Host *h, SmushEngine *e, SmushStatus *status)
{
    int best = -1, i;

    for (i = 0; i < h->nsched; i++) {
        if (best < 0 || h->sched[i].at < h->sched[best].at ||
            (h->sched[i].at == h->sched[best].at && h->sched[i].id < h->sched[best].id))
            best = i;
    }
    if (best < 0)
        return -1;
    {
        uint32_t id = h->sched[best].id;
        double at = h->sched[best].at;

        h->sched[best] = h->sched[h->nsched - 1];
        h->nsched--;
        h->now = at;
        *status = smush_engine_fire_timer(e, id);
        return (int)id;
    }
}

/* ------------------------------------------------------------------ checks */

#define EXPECT(cond, ...)                                                                                    \
    do {                                                                                                     \
        if (!(cond)) {                                                                                       \
            g_fails++;                                                                                       \
            printf("  FAIL %s:%d: ", __FILE__, __LINE__);                                                    \
            printf(__VA_ARGS__);                                                                             \
            printf("\n");                                                                                    \
        }                                                                                                    \
    } while (0)

const char *status_name(SmushStatus st)
{
    switch (st) {
    case SMUSH_OK: return "OK";
    case SMUSH_ERR_EXCEPTION: return "EXCEPTION";
    case SMUSH_ERR_INTERRUPTED: return "INTERRUPTED";
    case SMUSH_ERR_OOM: return "OOM";
    case SMUSH_ERR_TOO_LARGE: return "TOO_LARGE";
    case SMUSH_ERR_INVALID: return "INVALID";
    case SMUSH_ERR_QUOTA: return "QUOTA";
    default: return "?";
    }
}

int msg_count_starting(const Host *h, const char *prefix)
{
    int i, n = 0;

    for (i = 0; i < h->nmsgs; i++)
        if (strncmp(h->msgs[i].json, prefix, strlen(prefix)) == 0)
            n++;
    return n;
}

int msg_index_containing(const Host *h, const char *needle)
{
    int i;

    for (i = 0; i < h->nmsgs; i++)
        if (strstr(h->msgs[i].json, needle))
            return i;
    return -1;
}

int any_msg_contains(const Host *h, const char *needle)
{
    return msg_index_containing(h, needle) >= 0;
}

const char *last_msg(const Host *h)
{
    return h->nmsgs ? h->msgs[h->nmsgs - 1].json : "(none)";
}

void dump_msgs(const Host *h)
{
    int i;

    for (i = 0; i < h->nmsgs; i++)
        printf("    msg[%d] (%zu bytes): %.*s%s\n", i, h->msgs[i].len, MAX_MSG_PRINT, h->msgs[i].json,
               h->msgs[i].len > MAX_MSG_PRINT ? "..." : "");
}

void run_case(const char *name, void (*fn)(void))
{
    host_reset(&host);
    g_fails = 0;
    fn();
    g_cases++;
    g_total_fails += g_fails;
    if (g_fails)
        printf("FAIL %s (%d check(s) failed)\n", name, g_fails);
    else
        printf("PASS %s\n", name);
    fflush(stdout);
}

/* ------------------------------------------------------------------ helpers */

double wall_ms(void)
{
    struct timespec ts;

    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (double)ts.tv_sec * 1000.0 + (double)ts.tv_nsec / 1e6;
}

char *read_file(const char *path, size_t *out_len)
{
    FILE *f;
    long sz;
    char *buf;
    size_t got;

    f = fopen(path, "rb");
    if (!f)
        return NULL;
    if (fseek(f, 0, SEEK_END) != 0 || (sz = ftell(f)) < 0) {
        fclose(f);
        return NULL;
    }
    rewind(f);
    buf = (char *)malloc((size_t)sz + 1);
    if (!buf) {
        fclose(f);
        return NULL;
    }
    got = fread(buf, 1, (size_t)sz, f);
    fclose(f);
    buf[got] = '\0';
    *out_len = got;
    return buf;
}

int has_embedded_nul(const char *s, size_t len)
{
    size_t i;

    for (i = 0; i < len; i++)
        if (s[i] == '\0')
            return 1;
    return 0;
}

char *fixture_path(const char *name)
{
    static char path[700];

    snprintf(path, sizeof path, "%s/%s", g_fixture_dir, name);
    return path;
}

/* Create an engine and evaluate a fixture; asserts the expected status. */
SmushEngine *eval_fixture(const char *file, const SmushLimits *lim, SmushStatus expect)
{
    SmushEngine *e;
    char *src;
    size_t len = 0;
    SmushStatus st;

    src = read_file(fixture_path(file), &len);
    if (!src) {
        g_fails++;
        printf("  FAIL cannot read fixture %s\n", fixture_path(file));
        return NULL;
    }
    e = smush_engine_new(lim, &host_callbacks, &host);
    if (!e) {
        free(src);
        g_fails++;
        printf("  FAIL smush_engine_new returned NULL\n");
        return NULL;
    }
    st = smush_engine_eval(e, src, len, file);
    free(src);
    EXPECT(st == expect, "eval %s: expected %s, got %s (last_error=%s)", file, status_name(expect),
           status_name(st), smush_engine_last_error(e));
    if (st != expect) {
        dump_msgs(&host);
        smush_engine_free(e);
        return NULL;
    }
    return e;
}

void expect_dead(SmushEngine *e)
{
    SmushStatus st = smush_engine_start(e);

    EXPECT(st == SMUSH_ERR_INVALID, "expected INVALID after death, got %s", status_name(st));
    st = smush_engine_deliver(e, "{}", 2);
    EXPECT(st == SMUSH_ERR_INVALID, "expected INVALID deliver after death, got %s", status_name(st));
    st = smush_engine_drain(e);
    EXPECT(st == SMUSH_ERR_INVALID, "expected INVALID drain after death, got %s", status_name(st));
    st = smush_engine_fire_timer(e, 1);
    EXPECT(st == SMUSH_ERR_INVALID, "expected INVALID fire_timer after death, got %s", status_name(st));
}

/* Commit tree used by several fixtures. */
SmushLimits limits_for(const char *profile)
{
    SmushLimits lim = smush_engine_default_limits(profile);

    return lim;
}

SmushStatus deliver_str(SmushEngine *e, const char *json)
{
    return smush_engine_deliver(e, json, strlen(json));
}

