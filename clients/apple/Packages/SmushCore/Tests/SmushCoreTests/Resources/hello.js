(function () {
  var instanceId = "demo-hello";
  function commit() {
    __smushHost.post(JSON.stringify({
      type: "ui.commit",
      protocol: 1,
      instanceId: instanceId,
      revision: 1,
      root: {
        id: "screen-1",
        type: "Screen",
        props: { title: "Hello Smush" },
        children: [
          {
            id: "stack-1",
            type: "VStack",
            props: { spacing: 8 },
            children: [
              {
                id: "greeting",
                type: "Text",
                props: { text: "Hello from Smush", testId: "hello-text" },
                children: []
              }
            ]
          }
        ]
      }
    }));
  }

  globalThis.__smushGuest = {
    start: function () {
      __smushHost.post(JSON.stringify({ type: "ready", entryKind: "script" }));
      commit();
    },
    receive: function (_json) {}
  };
})();
