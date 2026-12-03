// harness fixture: 3 timers, 1 cleared, callbacks with args, then the pending-timer quota (task case 4)
"use strict";
(function () {
    var h = globalThis.__smushHost;
    var order = [];
    var fired = 0;
    function on(label) {
        order.push(label);
        fired += 1;
        if (fired === 2) {
            h.post(JSON.stringify({ type: "log", level: "info", message: "order=" + order.join(",") }));
        }
    }
    globalThis.__smushGuest = {
        start: function () {
            var t1 = setTimeout(on, 100, "A");
            var t2 = setTimeout(on, 200, "B");
            var t3 = setTimeout(on, 300, "C");
            if (t1 !== 1 || t2 !== 2 || t3 !== 3) {
                throw new Error("timer ids must increment from 1, got " + t1 + "," + t2 + "," + t3);
            }
            clearTimeout(t2);
            clearTimeout(9999); /* unknown id: no-op */
            h.post(JSON.stringify({ type: "log", level: "info", message: "scheduled" }));
        },
        receive: function (m) {
            var msg = JSON.parse(m), created = 0, error = "none", i;
            if (msg.type !== "harness.quota") {
                return;
            }
            try {
                for (i = 0; i < 300; i++) {
                    setTimeout(function () {}, 10 + i, i);
                    created += 1;
                }
            } catch (e) {
                error = e.name;
            }
            h.post(JSON.stringify({
                type: "log",
                level: "info",
                message: "quota created=" + created + " error=" + error
            }));
        }
    };
})();
