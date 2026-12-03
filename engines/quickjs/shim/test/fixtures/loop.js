// harness fixture: tight loop in start() must hit the slice deadline (task case 5)
"use strict";
globalThis.__smushGuest = {
    start: function () {
        var x = 0;
        while (true) {
            x = (x + 1) | 0;
        }
    },
    receive: function () {}
};
