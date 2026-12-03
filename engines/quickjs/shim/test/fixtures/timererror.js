// harness fixture: a timer callback that throws must be posted as an error log, not kill the engine
"use strict";
(function () {
    globalThis.__smushGuest = {
        start: function () {
            setTimeout(function () {
                throw new Error("timer-boom");
            }, 10);
        },
        receive: function () {
            globalThis.__smushHost.post(JSON.stringify({ type: "log", level: "info", message: "alive" }));
        }
    };
})();
