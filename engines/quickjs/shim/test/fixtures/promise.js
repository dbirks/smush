// harness fixture: promise chain inside one slice + a bridge request/response round trip (task case 3)
"use strict";
(function () {
    var h = globalThis.__smushHost;
    globalThis.__smushGuest = {
        start: function () {
            Promise.resolve(1)
                .then(function (v) { return v + 1; })
                .then(function (v) {
                    console.log("chain=" + v);
                    h.post(JSON.stringify({
                        type: "bridge.request",
                        requestId: "r1",
                        method: "device.getInfo",
                        args: {},
                        version: 1
                    }));
                });
        },
        receive: function (m) {
            var msg = JSON.parse(m);
            if (msg.type === "bridge.response" && msg.requestId === "r1") {
                Promise.resolve(msg.result.answer).then(function (n) {
                    h.post(JSON.stringify({ type: "log", level: "info", message: "value=" + n }));
                });
            } else if (msg.type === "harness.reject") {
                Promise.reject(new Error("boom"));
            }
        }
    };
})();
