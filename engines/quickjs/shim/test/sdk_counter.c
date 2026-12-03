#include "harness.h"

static int field(const char *json, const char *key, char *out, size_t size)
{
    char pattern[80];
    snprintf(pattern, sizeof(pattern), "\"%s\":\"", key);
    const char *start = strstr(json, pattern);
    if (!start) return 0;
    start += strlen(pattern);
    const char *end = strchr(start, '"');
    if (!end || (size_t)(end - start) >= size) return 0;
    memcpy(out, start, (size_t)(end - start)); out[end - start] = 0;
    return 1;
}

void case_sdk_counter(void)
{
    size_t len;
    char *src = read_file("../../../protocol/fixtures/bundles/sdk-counter/bundle.js", &len);
    EXPECT(src != NULL, "SDK fixture missing");
    if (!src) return;
    SmushLimits lim = limits_for("watch");
    /* Allow for sanitizer overhead and concurrent CI jobs when compiling the SDK bundle. */
    lim.slice_ms = 1000;
    SmushEngine *e = smush_engine_new(&lim, &host_callbacks, &host);
    EXPECT(e != NULL, "engine allocation failed");
    if (!e) { free(src); return; }
    SmushStatus st = smush_engine_eval(e, src, len, "sdk-counter.js");
    free(src);
    EXPECT(st == SMUSH_OK, "eval: %s", smush_engine_last_error(e));
    st = smush_engine_start(e);
    EXPECT(st == SMUSH_OK, "start: %s", smush_engine_last_error(e));
    char request[128], response[512];
    int index = msg_index_containing(&host, "storage.get");
    if (index < 0 || !field(host.msgs[index].json, "requestId", request, sizeof(request))) {
        EXPECT(0, "storage.get request missing"); goto done;
    }
    snprintf(response, sizeof(response), "{\"type\":\"bridge.response\",\"response\":{\"v\":1,\"requestId\":\"%s\",\"ok\":true,\"result\":{\"found\":false}}}", request);
    EXPECT(deliver_str(e, response) == SMUSH_OK, "storage.get response failed");
    index = msg_index_containing(&host, "\"text\":\"0\"");
    if (index < 0) { EXPECT(0, "initial count missing: %s", last_msg(&host)); goto done; }
    char instance[128], handler[128], node[128];
    const char *button = strstr(host.msgs[index].json, "\"type\":\"Button\"");
    const char *node_start = NULL;
    const char *cursor = host.msgs[index].json;
    while (button && (cursor = strstr(cursor, "\"id\":\"")) && cursor < button) {
        node_start = cursor;
        cursor += 6;
    }
    const char *rev = strstr(host.msgs[index].json, "\"revision\":");
    int revision = rev ? atoi(rev + strlen("\"revision\":")) : -1;
    if (!button || !node_start || !field(host.msgs[index].json, "instanceId", instance, sizeof(instance)) ||
        !field(button, "onPress", handler, sizeof(handler)) || !field(node_start, "id", node, sizeof(node))) {
        EXPECT(0, "button event fields missing"); goto done;
    }
    snprintf(response, sizeof(response), "{\"type\":\"ui.event\",\"event\":{\"instanceId\":\"%s\",\"revision\":%d,\"nodeId\":\"%s\",\"eventType\":\"press\",\"handlerId\":\"%s\"}}", instance, revision, node, handler);
    EXPECT(deliver_str(e, response) == SMUSH_OK, "event failed");
    index = msg_index_containing(&host, "storage.set");
    if (index < 0 || !field(host.msgs[index].json, "requestId", request, sizeof(request))) {
        EXPECT(0, "storage.set request missing"); goto done;
    }
    snprintf(response, sizeof(response), "{\"type\":\"bridge.response\",\"response\":{\"v\":1,\"requestId\":\"%s\",\"ok\":true,\"result\":{}}}", request);
    EXPECT(deliver_str(e, response) == SMUSH_OK, "storage.set response failed");
    EXPECT(any_msg_contains(&host, "\"text\":\"1\""), "updated count missing: %s", last_msg(&host));
done:
    smush_engine_free(e);
}
