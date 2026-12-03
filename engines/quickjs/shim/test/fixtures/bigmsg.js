// harness fixture: a 2 MiB post must be rejected in JS with RangeError (task case 8)
"use strict";
(function () {
    var big = "x";
    while (big.length < 2 * 1024 * 1024) {
        big += big;
    }
    globalThis.__smushGuest = {
        start: function () {
            var h = globalThis.__smushHost, rejected = "none";
            try {
                h.post(JSON.stringify({ type: "log", level: "info", message: big }));
            } catch (e) {
                rejected = e.name;
            }
            h.post(JSON.stringify({
                type: "log", level: "info",
                message: "rejected=" + rejected + " len=" + big.length
            }));
            h.post(JSON.stringify({
                type: "ui.commit",
                tree: { protocol: 1, instanceId: "i1", revision: 1,
                    root: { id: "n0", type: "Text", props: { text: "ok" }, children: [] } }
            }));
        },
        receive: function () {}
    };
})();
