// harness fixture: no host-side globals may be reachable; __smushHost must not be replaceable (task case 7)
"use strict";
(function () {
    var names = ["std", "os", "print", "scriptArgs", "fetch", "require", "XMLHttpRequest", "process",
        "gc", "navigator", "atob", "btoa", "escape", "unescape", "performance", "Buffer", "module"];
    var g = globalThis;
    var parts = [];
    var overwrite = "none", postType = "missing", i;
    for (i = 0; i < names.length; i++) {
        parts.push(names[i] + "=" + typeof g[names[i]]);
    }
    try {
        g.__smushHost = null;
        overwrite = "assigned";
    } catch (e) {
        overwrite = e.name;
    }
    postType = typeof g.__smushHost.post;
    parts.push("overwrite=" + overwrite);
    parts.push("post=" + postType);
    globalThis.__smushGuest = {
        start: function () {
            g.__smushHost.post(JSON.stringify({ type: "log", level: "info", message: parts.join(" ") }));
            g.__smushHost.post(JSON.stringify({
                type: "log", level: "info",
                message: "globals=" + Object.getOwnPropertyNames(g).sort().join(",")
            }));
        },
        receive: function () {}
    };
})();
