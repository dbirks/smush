// harness fixture: minimal guest that commits a single-node tree (task case 1)
"use strict";
(function () {
    var h = globalThis.__smushHost;
    if (typeof h.now() !== "number") {
        throw new Error("__smushHost.now() must return a number");
    }
    globalThis.__smushGuest = {
        start: function () {
            h.post(JSON.stringify({
                type: "ui.commit",
                tree: {
                    protocol: 1,
                    instanceId: "i1",
                    revision: 1,
                    root: { id: "n0", type: "Text", props: { text: "Hello" }, children: [] }
                }
            }));
        },
        receive: function (m) {
            JSON.parse(m);
        }
    };
})();
