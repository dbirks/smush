/*
 * harness.c — Linux test harness cases for the shared native engine shim (R-01, R-04, AC-07, AC-30).
 *
 * Each case loads a JS fixture against the fake host in harness_host.c; the last case replays the shared
 * protocol fixtures (protocol/fixtures/ui/valid-*.json) when they exist.
 *
 * Build/run: make -C engines/quickjs/shim test
 * Licensed Apache-2.0 (Smush).
 */
#include <dirent.h>
#include <sys/stat.h>
#include <time.h>

#include "harness.h"

/* ------------------------------------------------------------------ cases */

static void case_hello(void)
{
    SmushLimits lim = limits_for("watch");
    SmushEngine *e = eval_fixture("hello.js", &lim, SMUSH_OK);
    SmushStatus st;

    if (!e)
        return;
    st = smush_engine_start(e);
    EXPECT(st == SMUSH_OK, "start: expected OK, got %s (%s)", status_name(st), smush_engine_last_error(e));
    EXPECT(host.nmsgs == 1, "expected exactly 1 message, got %d", host.nmsgs);
    EXPECT(msg_count_starting(&host, "{\"type\":\"ui.commit\"") == 1, "expected exactly one ui.commit: %s",
           last_msg(&host));
    EXPECT(any_msg_contains(&host, "\"instanceId\":\"i1\""), "commit missing instanceId: %s", last_msg(&host));
    EXPECT(any_msg_contains(&host, "\"text\":\"Hello\""), "commit missing text: %s", last_msg(&host));
    EXPECT(smush_engine_last_error(e)[0] == '\0', "last_error should be empty, got %s",
           smush_engine_last_error(e));
    printf("    memory after hello: %zu bytes (JS heap in use, 16 MiB limit)\n",
           smush_engine_memory_used(e));
    /* deliver with no receive handler error: the guest has one, so this must be accepted */
    st = deliver_str(e, "{\"type\":\"lifecycle\",\"phase\":\"resume\"}");
    EXPECT(st == SMUSH_OK, "deliver lifecycle: expected OK, got %s (%s)", status_name(st),
           smush_engine_last_error(e));
    smush_engine_free(e);
}

static void case_no_guest(void)
{
    SmushLimits lim = limits_for("phone");
    SmushEngine *e = eval_fixture("noguest.js", &lim, SMUSH_OK);
    SmushStatus st;

    if (!e)
        return;
    st = smush_engine_start(e);
    EXPECT(st == SMUSH_ERR_INVALID, "start without __smushGuest: expected INVALID, got %s", status_name(st));
    EXPECT(strstr(smush_engine_last_error(e), "__smushGuest") != NULL, "error should name __smushGuest: %s",
           smush_engine_last_error(e));
    st = deliver_str(e, "{\"type\":\"lifecycle\",\"phase\":\"start\"}");
    EXPECT(st == SMUSH_ERR_INVALID, "deliver without __smushGuest: expected INVALID, got %s", status_name(st));
    smush_engine_free(e);
}

static void case_counter(void)
{
    SmushLimits lim = limits_for("watch");
    SmushEngine *e = eval_fixture("counter.js", &lim, SMUSH_OK);
    SmushStatus st;

    if (!e)
        return;
    st = smush_engine_start(e);
    EXPECT(st == SMUSH_OK, "start: %s (%s)", status_name(st), smush_engine_last_error(e));
    EXPECT(host.nmsgs == 1, "expected 1 commit after start, got %d", host.nmsgs);
    EXPECT(any_msg_contains(&host, "\"revision\":1") && any_msg_contains(&host, "\"text\":\"0\""),
           "first commit should be revision 1 with text 0: %s", last_msg(&host));
    st = deliver_str(e, "{\"type\":\"ui.event\",\"instanceId\":\"i1\",\"nodeId\":\"n0\","
                         "\"event\":\"press\",\"data\":{}}");
    EXPECT(st == SMUSH_OK, "deliver ui.event: %s (%s)", status_name(st), smush_engine_last_error(e));
    EXPECT(host.nmsgs == 2, "expected 2 commits, got %d", host.nmsgs);
    EXPECT(msg_count_starting(&host, "{\"type\":\"ui.commit\"") == 2, "expected two ui.commit messages");
    EXPECT(strstr(last_msg(&host), "\"revision\":2") != NULL && strstr(last_msg(&host), "\"text\":\"1\"") != NULL,
           "second commit should be revision 2 with text 1: %s", last_msg(&host));
    smush_engine_free(e);
}

static void case_promise(void)
{
    SmushLimits lim = limits_for("watch");
    SmushEngine *e = eval_fixture("promise.js", &lim, SMUSH_OK);
    SmushStatus st;
    int idx;

    if (!e)
        return;
    st = smush_engine_start(e);
    EXPECT(st == SMUSH_OK, "start: %s (%s)", status_name(st), smush_engine_last_error(e));
    /* the microtask chain must have resolved inside the implicit drain of start() */
    idx = msg_index_containing(&host, "chain=2");
    EXPECT(idx == 0, "expected the chained log as message 0, got index %d (%d messages)", idx, host.nmsgs);
    idx = msg_index_containing(&host, "\"type\":\"bridge.request\"");
    EXPECT(idx == 1, "expected a bridge.request after the chain, got index %d", idx);
    EXPECT(any_msg_contains(&host, "\"requestId\":\"r1\""), "bridge.request must carry requestId: %s",
           last_msg(&host));
    st = deliver_str(e,
                     "{\"type\":\"bridge.response\",\"requestId\":\"r1\",\"ok\":true,"
                     "\"result\":{\"answer\":42}}");
    EXPECT(st == SMUSH_OK, "deliver bridge.response: %s (%s)", status_name(st), smush_engine_last_error(e));
    EXPECT(any_msg_contains(&host, "value=42"), "expected value=42 after the response, got %s",
           last_msg(&host));
    st = smush_engine_drain(e);
    EXPECT(st == SMUSH_OK, "explicit drain: %s", status_name(st));
    /* an unhandled rejection is reported as an error log, not a crash */
    st = deliver_str(e, "{\"type\":\"harness.reject\"}");
    EXPECT(st == SMUSH_OK, "deliver harness.reject: %s", status_name(st));
    EXPECT(any_msg_contains(&host, "\"level\":\"error\"") && any_msg_contains(&host, "boom"),
           "unhandled rejection should post an error log, got %s", last_msg(&host));
    smush_engine_free(e);
}

static void case_timers(void)
{
    SmushLimits lim = limits_for("watch");
    SmushEngine *e = eval_fixture("timers.js", &lim, SMUSH_OK);
    SmushStatus st;
    int id, fired = 0;

    if (!e)
        return;
    st = smush_engine_start(e);
    EXPECT(st == SMUSH_OK, "start: %s (%s)", status_name(st), smush_engine_last_error(e));
    EXPECT(host.nsched == 2, "expected 2 scheduled timers after clearTimeout, got %d", host.nsched);
    EXPECT(host.cancelled == 1, "expected 1 cancel_timer call, got %d", host.cancelled);
    EXPECT(!host_scheduled(&host, 2), "cleared timer 2 must have been cancelled");
    while (fired < 4 && (id = host_fire_next(&host, e, &st)) >= 0) {
        fired++;
        EXPECT(st == SMUSH_OK, "fire_timer %d: %s (%s)", id, status_name(st), smush_engine_last_error(e));
    }
    EXPECT(fired == 2, "expected 2 timers fired, got %d", fired);
    EXPECT(any_msg_contains(&host, "order=A,C"), "timers must fire in due order: %s", last_msg(&host));
    EXPECT(smush_engine_pending_timers(e) == 0, "no timers should remain pending");

    st = deliver_str(e, "{\"type\":\"harness.quota\"}");
    EXPECT(st == SMUSH_OK, "deliver harness.quota: %s (%s)", status_name(st), smush_engine_last_error(e));
    EXPECT(any_msg_contains(&host, "created=256"), "expected 256 timers created before the throw: %s",
           last_msg(&host));
    EXPECT(any_msg_contains(&host, "error=RangeError"), "expected a RangeError from the 257th setTimeout: %s",
           last_msg(&host));
    EXPECT(smush_engine_pending_timers(e) == 256, "expected 256 pending timers, got %u",
           smush_engine_pending_timers(e));
    EXPECT(host.nsched == 256, "host queue should hold 256 timers, got %d", host.nsched);
    smush_engine_free(e); /* must cancel every pending timer */
    EXPECT(host.nsched == 0, "free must cancel all timers, %d left", host.nsched);
}

static void case_loop(void)
{
    SmushLimits lim = limits_for("phone");
    SmushEngine *e;
    SmushStatus st;
    double t0, dt;
    const uint32_t slice = 50;

    lim.slice_ms = slice;
    e = eval_fixture("loop.js", &lim, SMUSH_OK);
    if (!e)
        return;
    t0 = wall_ms();
    st = smush_engine_start(e);
    dt = wall_ms() - t0;
    EXPECT(st == SMUSH_ERR_INTERRUPTED, "expected INTERRUPTED, got %s", status_name(st));
    EXPECT(dt >= (double)slice - 5.0, "interrupted too early: %.2f ms", dt);
    EXPECT(dt <= (double)slice + 50.0, "interrupt latency must stay within slice_ms+50ms, got %.2f ms", dt);
    printf("    interrupt latency: %.2f ms (slice_ms=%u, requirement <= %u ms)\n", dt, slice, slice + 50);
    EXPECT(strstr(smush_engine_last_error(e), "interrupt") != NULL, "last_error should mention interrupted: %s",
           smush_engine_last_error(e));
    expect_dead(e);
    smush_engine_free(e);
}

static void case_oom(void)
{
    SmushLimits lim = limits_for("watch"); /* 16 MiB */
    SmushEngine *e;
    SmushStatus st;

    lim.slice_ms = 5000; /* the allocation loop needs more than one slice */
    e = eval_fixture("oom.js", &lim, SMUSH_OK);
    if (!e)
        return;
    st = smush_engine_start(e);
    EXPECT(st == SMUSH_ERR_OOM, "expected OOM, got %s (%s)", status_name(st), smush_engine_last_error(e));
    printf("    oom: last_error=%.120s memory_used=%zu bytes\n", smush_engine_last_error(e),
           smush_engine_memory_used(e));
    EXPECT(strstr(smush_engine_last_error(e), "out of memory") != NULL, "last_error should say out of memory");
    expect_dead(e);
    smush_engine_free(e);
    printf("    process survived the OOM (still running)\n");
}

static void case_globals(void)
{
    SmushLimits lim = limits_for("watch");
    SmushEngine *e = eval_fixture("globals.js", &lim, SMUSH_OK);
    static const char *const forbidden[] = { "std",  "os",    "print",         "scriptArgs", "fetch",
                                             "require", "XMLHttpRequest", "process",         "gc",
                                             "navigator", "atob", "btoa",     "escape",      "unescape",
                                             "performance", "Buffer",        NULL };
    const char *const *n;
    char needle[64];
    SmushStatus st;
    int shown = 0;

    if (!e)
        return;
    st = smush_engine_start(e);
    EXPECT(st == SMUSH_OK, "start: %s (%s)", status_name(st), smush_engine_last_error(e));
    for (n = forbidden; *n; n++) {
        snprintf(needle, sizeof needle, "%s=undefined", *n);
        EXPECT(msg_index_containing(&host, needle) == 0, "global %s must be undefined, message 0: %s", *n,
               host.nmsgs ? host.msgs[0].json : "(none)");
    }
    EXPECT(any_msg_contains(&host, "post=function"), "__smushHost.post must still be a function: %s",
           last_msg(&host));
    EXPECT(any_msg_contains(&host, "overwrite=TypeError"),
           "assigning to __smushHost must throw in strict mode: %s", last_msg(&host));
    if (host.nmsgs >= 2) {
        printf("    globals: %.2000s\n", host.msgs[1].json);
        shown = 1;
    }
    EXPECT(shown, "expected a globals listing message");
    smush_engine_free(e);
}

static void case_bigmsg(void)
{
    SmushLimits lim = limits_for("phone");
    SmushEngine *e = eval_fixture("bigmsg.js", &lim, SMUSH_OK);
    SmushStatus st;
    int i;

    if (!e)
        return;
    st = smush_engine_start(e);
    EXPECT(st == SMUSH_OK, "start: %s (%s)", status_name(st), smush_engine_last_error(e));
    EXPECT(any_msg_contains(&host, "rejected=RangeError len=2097152"),
           "a 2 MiB post must throw RangeError in JS, got %d messages, last=%s", host.nmsgs, last_msg(&host));
    EXPECT(any_msg_contains(&host, "\"text\":\"ok\""), "the guest must keep working after the rejection");
    for (i = 0; i < host.nmsgs; i++)
        EXPECT(host.msgs[i].len <= lim.max_message_bytes, "message %d is %zu bytes > %zu", i,
               host.msgs[i].len, lim.max_message_bytes);
    EXPECT(host.nmsgs == 2, "expected 2 messages (rejection log + commit), got %d", host.nmsgs);
    smush_engine_free(e);
}

static void case_stack(void)
{
    SmushLimits lim = limits_for("watch");
    SmushEngine *e = eval_fixture("stack.js", &lim, SMUSH_OK);
    SmushStatus st;

    if (!e)
        return;
    st = smush_engine_start(e);
    EXPECT(st == SMUSH_OK, "start: %s (%s)", status_name(st), smush_engine_last_error(e));
    EXPECT(any_msg_contains(&host, "stack=RangeError"), "deep recursion must throw RangeError: %s",
           last_msg(&host));
    EXPECT(any_msg_contains(&host, "Maximum call stack"), "expected the stack overflow message: %s",
           last_msg(&host));
    EXPECT(host.nmsgs == 1, "expected exactly the stack report message, got %d", host.nmsgs);
    smush_engine_free(e);
}

static void case_bad_input(void)
{
    SmushLimits lim = limits_for("watch");
    SmushEngine *e = eval_fixture("counter.js", &lim, SMUSH_OK);
    SmushStatus st;
    static const char with_nul[] = "{\"type\":\"lifecycle\",\"phase\":\"start\"}\0";

    if (!e)
        return;
    st = smush_engine_deliver(e, NULL, 0);
    EXPECT(st == SMUSH_ERR_INVALID, "null message: expected INVALID, got %s", status_name(st));
    st = smush_engine_deliver(e, "", 0);
    EXPECT(st == SMUSH_ERR_INVALID, "empty message: expected INVALID, got %s", status_name(st));
    st = smush_engine_deliver(e, with_nul, sizeof with_nul - 1);
    EXPECT(st == SMUSH_ERR_INVALID, "embedded NUL: expected INVALID, got %s", status_name(st));
    st = smush_engine_deliver(e, "\xff\xfe", 2);
    EXPECT(st == SMUSH_ERR_INVALID, "invalid UTF-8: expected INVALID, got %s", status_name(st));
    {
        char *big = (char *)malloc(lim.max_message_bytes + 1);
        memset(big, 'a', lim.max_message_bytes + 1);
        st = smush_engine_deliver(e, big, lim.max_message_bytes + 1);
        EXPECT(st == SMUSH_ERR_TOO_LARGE, "oversized deliver: expected TOO_LARGE, got %s", status_name(st));
        free(big);
    }
    st = smush_engine_eval(e, "\xff\xfe", 2, "bad.js");
    EXPECT(st == SMUSH_ERR_INVALID, "invalid UTF-8 bundle: expected INVALID, got %s", status_name(st));
    /* an unparseable message reaches the guest, which is the guest's problem (it throws) */
    st = deliver_str(e, "not json");
    EXPECT(st == SMUSH_ERR_EXCEPTION, "guest throw on bad JSON: expected EXCEPTION, got %s", status_name(st));
    EXPECT(strstr(smush_engine_last_error(e), "SyntaxError") != NULL,
           "last_error should carry the JS error name: %s", smush_engine_last_error(e));
    EXPECT(strstr(smush_engine_last_error(e), "\n") != NULL, "last_error should include a stack");
    /* a JS string with an embedded NUL must be rejected by __smushHost.post */
    {
        static const char nul_src[] =
            "globalThis.__smushGuest = { start: function () { var n = 'none';"
            " try { __smushHost.post('a\\u0000b'); } catch (err) { n = err.name; }"
            " __smushHost.post(JSON.stringify({ type: 'log', level: 'info', message: 'nul=' + n })); },"
            " receive: function () {} };";
        st = smush_engine_eval(e, nul_src, sizeof nul_src - 1, "nul.js");
        EXPECT(st == SMUSH_OK, "inline nul bundle: %s (%s)", status_name(st), smush_engine_last_error(e));
    }
    st = smush_engine_start(e);
    EXPECT(st == SMUSH_OK, "start after the nul bundle: %s (%s)", status_name(st),
           smush_engine_last_error(e));
    EXPECT(any_msg_contains(&host, "nul=TypeError"), "embedded NUL must be rejected, got %s",
           last_msg(&host));
    EXPECT(!any_msg_contains(&host, "nul=none"), "the nul-bearing message must not reach the host");
    EXPECT(smush_engine_start(e) == SMUSH_OK, "engine stays usable after a caught JS error");
    smush_engine_free(e);
}

static void case_console(void)
{
    SmushEngine *e = eval_fixture("console.js", NULL, SMUSH_OK);
    SmushStatus st;
    int idx;

    if (!e)
        return;
    st = smush_engine_start(e);
    EXPECT(st == SMUSH_OK, "start: %s (%s)", status_name(st), smush_engine_last_error(e));
    EXPECT(msg_count_starting(&host, "{\"type\":\"log\"") == 6, "expected 6 console messages, got %d",
           host.nmsgs);
    EXPECT(any_msg_contains(&host, "hello 1 [object Object]"),
           "console.log must String() and join args with a space: %s", host.nmsgs ? host.msgs[0].json : "(none)");
    EXPECT(any_msg_contains(&host, "\"level\":\"warn\""), "console.warn must use level warn");
    EXPECT(any_msg_contains(&host, "\"level\":\"error\""), "console.error must use level error");
    EXPECT(any_msg_contains(&host, "\"level\":\"debug\""), "console.debug must use level debug");
    idx = msg_index_containing(&host, "truncstart");
    EXPECT(idx >= 0, "expected the truncation message");
    if (idx >= 0) {
        EXPECT(host.msgs[idx].len < 4096 + 200, "console output must be truncated to 4096 bytes, got %zu",
               host.msgs[idx].len);
        EXPECT(!any_msg_contains(&host, "truncend=missing"),
               "the truncated tail must not reach the host");
    }
    smush_engine_free(e);
}

/* Replay every protocol/fixtures/ui/valid-*.json as a guest commit. */
static int cmp_str(const void *a, const void *b)
{
    return strcmp(*(const char *const *)a, *(const char *const *)b);
}

static void case_protocol_fixtures(void)
{
    DIR *d = opendir(g_protocol_ui_dir);
    char *names[64];
    int nnames = 0, i, passed = 0;
    struct dirent *ent;

    if (!d) {
        printf("    SKIP no %s directory yet (protocol fixtures owned by another worker)\n",
               g_protocol_ui_dir);
        return;
    }
    while ((ent = readdir(d)) != NULL) {
        const char *n = ent->d_name;
        size_t l = strlen(n);

        if (strncmp(n, "valid-", 6) != 0 || l < 5 || strcmp(n + l - 5, ".json") != 0 || nnames >= 64)
            continue;
        names[nnames++] = strdup(n);
    }
    closedir(d);
    qsort(names, (size_t)nnames, sizeof names[0], cmp_str);
    for (i = 0; i < nnames; i++) {
        char path[700], *json, *src;
        size_t jlen = 0, slen;
        SmushEngine *e;
        SmushLimits lim = limits_for("watch");
        SmushStatus st;

        snprintf(path, sizeof path, "%s/%s", g_protocol_ui_dir, names[i]);
        json = read_file(path, &jlen);
        if (!json) {
            EXPECT(0, "cannot read %s", path);
            continue;
        }
        if (jlen == 0 || has_embedded_nul(json, jlen) || (json[0] != '{' && json[0] != '[')) {
            EXPECT(0, "%s is not inlineable JSON", path);
            free(json);
            continue;
        }
        slen = jlen + 512;
        src = (char *)malloc(slen);
        if (!src)
            abort();
        snprintf(src, slen,
                 "globalThis.__smushGuest = { start: function () { __smushHost.post(JSON.stringify("
                 "{type:\"ui.commit\", tree: %s})); }, receive: function () {} };",
                 json);
        free(json);
        host_reset(&host);
        e = smush_engine_new(&lim, &host_callbacks, &host);
        if (!e) {
            free(src);
            EXPECT(0, "engine create failed for %s", path);
            continue;
        }
        st = smush_engine_eval(e, src, strlen(src), path);
        free(src);
        if (st == SMUSH_OK)
            st = smush_engine_start(e);
        if (st == SMUSH_OK && msg_count_starting(&host, "{\"type\":\"ui.commit\"") == 1)
            passed++;
        else
            printf("    fixture %s: status=%s messages=%d error=%s\n", names[i], status_name(st), host.nmsgs,
                   smush_engine_last_error(e));
        smush_engine_free(e);
    }
    for (i = 0; i < nnames; i++)
        free(names[i]);
    EXPECT(nnames == 0 || passed == nnames, "protocol ui fixtures: %d/%d passed", passed, nnames);
    printf("    ui fixtures: %d/%d replayed and posted as ui.commit\n", passed, nnames);
}

static void case_limits(void)
{
    SmushLimits w = smush_engine_default_limits("watch");
    SmushLimits p = smush_engine_default_limits("phone");
    SmushLimits u = smush_engine_default_limits("tablet");

    EXPECT(w.memory_bytes == 16u * 1024u * 1024u, "watch memory: %zu", w.memory_bytes);
    EXPECT(w.stack_bytes == 512u * 1024u, "watch stack: %zu", w.stack_bytes);
    EXPECT(w.slice_ms == 100, "watch slice: %u", w.slice_ms);
    EXPECT(w.max_pending_timers == 256, "watch timers: %u", w.max_pending_timers);
    EXPECT(w.max_message_bytes == 1024u * 1024u, "watch message cap: %zu", w.max_message_bytes);
    EXPECT(p.memory_bytes == 32u * 1024u * 1024u, "phone memory: %zu", p.memory_bytes);
    EXPECT(u.memory_bytes == p.memory_bytes && u.slice_ms == p.slice_ms,
           "unknown profile must fall back to phone");
}

/* A timer callback that throws: posted as an error log, engine stays usable (AC-30). */
/* Callers (JNI byte arrays, Swift Data) pass buffers that are not NUL-terminated; eval must honour len. */
static void case_unterminated(void)
{
    SmushLimits lim = limits_for("watch");
    static const char src[] = "globalThis.__smushGuest = { start() { __smushHost.post('{\"type\":\"ready\"}'); } };"
                              ".garbage(";
    size_t len = sizeof(src) - 1 - strlen(".garbage(");
    SmushEngine *e = smush_engine_new(&lim, &host_callbacks, &host);
    SmushStatus st;

    EXPECT(e != NULL, "smush_engine_new returned NULL");
    if (!e)
        return;
    st = smush_engine_eval(e, src, len, "unterminated.js");
    EXPECT(st == SMUSH_OK, "eval of length-bounded source: %s (%s)", status_name(st), smush_engine_last_error(e));
    st = smush_engine_start(e);
    EXPECT(st == SMUSH_OK, "start: %s (%s)", status_name(st), smush_engine_last_error(e));
    EXPECT(msg_count_starting(&host, "{\"type\":\"ready\"") == 1, "expected ready: %s", last_msg(&host));
    smush_engine_free(e);
}

static void case_timer_error(void)
{
    SmushLimits lim = limits_for("watch");
    SmushEngine *e = eval_fixture("timererror.js", &lim, SMUSH_OK);
    SmushStatus st;
    int id, n = 0;

    if (!e)
        return;
    st = smush_engine_start(e);
    EXPECT(st == SMUSH_OK, "start: %s (%s)", status_name(st), smush_engine_last_error(e));
    EXPECT(host.nsched == 1, "expected 1 scheduled timer, got %d", host.nsched);
    while (n < 3 && (id = host_fire_next(&host, e, &st)) >= 0) {
        n++;
        EXPECT(st == SMUSH_ERR_EXCEPTION, "fire_timer %d: expected EXCEPTION, got %s", id, status_name(st));
    }
    EXPECT(n == 1, "expected 1 fired timer, got %d", n);
    EXPECT(any_msg_contains(&host, "\"level\":\"error\"") && any_msg_contains(&host, "timer-boom"),
           "the timer exception must be posted as an error log, messages=%d last=%s", host.nmsgs,
           last_msg(&host));
    st = deliver_str(e, "{\"type\":\"lifecycle\",\"phase\":\"stop\"}");
    EXPECT(st == SMUSH_OK, "engine stays usable after a timer exception: %s (%s)", status_name(st),
           smush_engine_last_error(e));
    EXPECT(smush_engine_pending_timers(e) == 0, "fired timer must be removed from the table");
    smush_engine_free(e);
}


/* ------------------------------------------------------------------ main */

int main(int argc, char **argv)
{
    const char *only = NULL;

    if (argc > 1)
        g_fixture_dir = argv[1];
    if (argc > 2)
        g_protocol_ui_dir = argv[2];
    if (argc > 3)
        only = argv[3];

#define RUN(name, fn)                                                                                        \
    do {                                                                                                     \
        if (!only || strcmp(only, name) == 0)                                                                \
            run_case(name, fn);                                                                              \
    } while (0)

    RUN("hello", case_hello);
    RUN("limits", case_limits);
    RUN("noguest", case_no_guest);
    RUN("counter", case_counter);
    RUN("sdk_counter", case_sdk_counter);
    RUN("promise", case_promise);
    RUN("timers", case_timers);
    RUN("timer_error", case_timer_error);
    RUN("loop", case_loop);
    RUN("oom", case_oom);
    RUN("globals", case_globals);
    RUN("bigmsg", case_bigmsg);
    RUN("stack", case_stack);
    RUN("bad_input", case_bad_input);
    RUN("unterminated", case_unterminated);
    RUN("console", case_console);
    RUN("protocol_ui_fixtures", case_protocol_fixtures);

    printf("SUMMARY: %d cases, %d failed checks\n", g_cases, g_total_fails);
    host_reset(&host);
    return g_total_fails == 0 ? 0 : 1;
}
