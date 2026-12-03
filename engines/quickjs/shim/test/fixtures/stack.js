// harness fixture: unbounded recursion must surface as a JS exception, not a crash (task case 9)
"use strict";
(function () {
    function deep(n) {
        return 1 + deep(n + 1); /* the addition prevents tail-call optimisation */
    }
    globalThis.__smushGuest = {
        start: function () {
            var name = "none", message = "";
            try {
                deep(0);
            } catch (e) {
                name = e.name;
                message = e.message;
            }
            globalThis.__smushHost.post(JSON.stringify({
                type: "log", level: "info", message: "stack=" + name + " msg=" + message
            }));
        },
        receive: function () {}
    };
})();
