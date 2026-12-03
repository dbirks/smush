(function () {
  var instanceId = "demo-counter";
  var count = 0;
  var revision = 0;

  function commit() {
    revision += 1;
    __smushHost.post(JSON.stringify({
      type: "ui.commit",
      protocol: 1,
      instanceId: instanceId,
      revision: revision,
      root: {
        id: "screen-1",
        type: "Screen",
        props: { title: "Counter" },
        children: [
          {
            id: "stack-1",
            type: "VStack",
            props: { spacing: 10 },
            children: [
              {
                id: "count-label",
                type: "Text",
                props: {
                  text: String(count),
                  testId: "count-value"
                },
                children: []
              },
              {
                id: "inc-btn",
                type: "Button",
                props: {
                  label: "Increment",
                  role: "primary",
                  testId: "increment",
                  accessibilityLabel: "Increment",
                  onPress: "h1"
                },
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
    receive: function (json) {
      var msg = JSON.parse(json);
      if (msg.type === "ui.event" && msg.handlerId === "h1") {
        count += 1;
        commit();
      }
    }
  };
})();
