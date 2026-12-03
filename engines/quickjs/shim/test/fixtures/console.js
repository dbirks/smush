// harness fixture: console.* -> {"type":"log"} with String()-ed args joined by a space, truncated to 4096
"use strict";
(function () {
    var filler = "x";
    while (filler.length < 5000) {
        filler += filler;
    }
    globalThis.__smushGuest = {
        start: function () {
            console.log("hello", 1, { a: 1 });
            console.info("info-line");
            console.warn("warn-line");
            console.error("error-line");
            console.debug("debug-line");
            console.log("truncstart", filler, "truncend=missing");
        },
        receive: function () {}
    };
})();
