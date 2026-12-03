#include <jni.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include "smush_engine.h"
#include "smush_engine_extra.h"

typedef struct {
    JavaVM *vm;
    jobject owner;
    SmushEngine *engine;
    jmethodID post, schedule, cancel;
} Bridge;

static JNIEnv *env_for(Bridge *b) {
    JNIEnv *env = NULL;
    return (*b->vm)->GetEnv(b->vm, (void **)&env, JNI_VERSION_1_6) == JNI_OK ? env : NULL;
}
static void post(void *ctx, const char *json, size_t len) {
    Bridge *b = ctx; JNIEnv *env = env_for(b);
    if (!env || len > INT32_MAX) return;
    jbyteArray bytes = (*env)->NewByteArray(env, (jsize)len);
    if (!bytes) return;
    (*env)->SetByteArrayRegion(env, bytes, 0, (jsize)len, (const jbyte *)json);
    (*env)->CallVoidMethod(env, b->owner, b->post, bytes);
    (*env)->DeleteLocalRef(env, bytes);
}
static double now_ms(void *ctx) {
    (void)ctx; struct timespec ts;
    clock_gettime(CLOCK_REALTIME, &ts);
    return (double)ts.tv_sec * 1000.0 + (double)ts.tv_nsec / 1000000.0;
}
static void schedule(void *ctx, uint32_t id, double delay) {
    Bridge *b = ctx; JNIEnv *env = env_for(b);
    if (env) (*env)->CallVoidMethod(env, b->owner, b->schedule, (jint)id, (jdouble)delay);
}
static void cancel(void *ctx, uint32_t id) {
    Bridge *b = ctx; JNIEnv *env = env_for(b);
    if (env) (*env)->CallVoidMethod(env, b->owner, b->cancel, (jint)id);
}
#define JNI(name) Java_com_smush_quickjs_QuickJsEngine_##name
JNIEXPORT jlong JNICALL JNI(nativeCreate)(JNIEnv *env, jobject owner) {
    Bridge *b = calloc(1, sizeof(*b));
    if (!b) return 0;
    (*env)->GetJavaVM(env, &b->vm);
    b->owner = (*env)->NewGlobalRef(env, owner);
    jclass cls = (*env)->GetObjectClass(env, owner);
    b->post = (*env)->GetMethodID(env, cls, "post", "([B)V");
    b->schedule = (*env)->GetMethodID(env, cls, "schedule", "(ID)V");
    b->cancel = (*env)->GetMethodID(env, cls, "cancel", "(I)V");
    (*env)->DeleteLocalRef(env, cls);
    if (b->owner && b->post && b->schedule && b->cancel) {
        SmushHostCallbacks callbacks = {post, now_ms, schedule, cancel};
        SmushLimits limits = smush_engine_default_limits("phone");
        b->engine = smush_engine_new(&limits, &callbacks, b);
    }
    if (!b->engine) { if (b->owner) (*env)->DeleteGlobalRef(env, b->owner); free(b); return 0; }
    return (jlong)(intptr_t)b;
}
static jint input(JNIEnv *env, jlong ptr, jbyteArray data, int eval) {
    Bridge *b = (Bridge *)(intptr_t)ptr;
    if (!b || !data) return SMUSH_ERR_INVALID;
    jsize len = (*env)->GetArrayLength(env, data);
    jbyte *bytes = (*env)->GetByteArrayElements(env, data, NULL);
    if (!bytes) return SMUSH_ERR_OOM;
    SmushStatus result = eval ? smush_engine_eval(b->engine, (const char *)bytes, (size_t)len, "guest.js") : smush_engine_deliver(b->engine, (const char *)bytes, (size_t)len);
    (*env)->ReleaseByteArrayElements(env, data, bytes, JNI_ABORT);
    return result;
}
JNIEXPORT jint JNICALL JNI(nativeEval)(JNIEnv *env, jobject owner, jlong p, jbyteArray data) { (void)owner; return input(env, p, data, 1); }
JNIEXPORT jint JNICALL JNI(nativeDeliver)(JNIEnv *env, jobject owner, jlong p, jbyteArray data) { (void)owner; return input(env, p, data, 0); }
JNIEXPORT jint JNICALL JNI(nativeStart)(JNIEnv *env, jobject owner, jlong p) { (void)env; (void)owner; Bridge *b = (Bridge *)(intptr_t)p; return b ? smush_engine_start(b->engine) : SMUSH_ERR_INVALID; }
JNIEXPORT void JNICALL JNI(nativeSetSliceMs)(JNIEnv *env, jobject owner, jlong p, jint ms) { (void)env; (void)owner; Bridge *b = (Bridge *)(intptr_t)p; if (b && ms >= 0) smush_engine_set_slice_ms(b->engine, (uint32_t)ms); }
JNIEXPORT jint JNICALL JNI(nativeFire)(JNIEnv *env, jobject owner, jlong p, jint id) { (void)env; (void)owner; Bridge *b = (Bridge *)(intptr_t)p; return b ? smush_engine_fire_timer(b->engine, (uint32_t)id) : SMUSH_ERR_INVALID; }
/* Last error as raw UTF-8 bytes: NewStringUTF would mangle 4-byte supplementary chars (CheckJNI aborts). */
JNIEXPORT jbyteArray JNICALL JNI(nativeError)(JNIEnv *env, jobject owner, jlong p) {
    (void)owner;
    Bridge *b = (Bridge *)(intptr_t)p;
    const char *fallback = "Engine closed";
    const char *msg = b ? smush_engine_last_error(b->engine) : fallback;
    if (!msg) msg = fallback;
    size_t len = strlen(msg);
    if (len > INT32_MAX) len = INT32_MAX;
    jbyteArray bytes = (*env)->NewByteArray(env, (jsize)len);
    if (!bytes) return NULL;
    (*env)->SetByteArrayRegion(env, bytes, 0, (jsize)len, (const jbyte *)msg);
    return bytes;
}
JNIEXPORT void JNICALL JNI(nativeFree)(JNIEnv *env, jobject owner, jlong p) { (void)owner; Bridge *b = (Bridge *)(intptr_t)p; if (!b) return; smush_engine_free(b->engine); (*env)->DeleteGlobalRef(env, b->owner); free(b); }
