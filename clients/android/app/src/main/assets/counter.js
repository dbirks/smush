(function () {
  let count = 0, revision = 0;
  function render() { __smushHost.post(JSON.stringify({type:'ui.commit',tree:{protocol:1,instanceId:'demo',revision:revision++,root:{id:'root',type:'VStack',props:{},children:[{id:'value',type:'Text',props:{text:String(count)},children:[]},{id:'increment',type:'Button',props:{label:'Increment',testId:'increment',onPress:'h1'},children:[]}]}}})); }
  globalThis.__smushGuest = {start: function(){render(); __smushHost.post(JSON.stringify({type:'ready',entryKind:'script'}));}, receive: function(json){let m=JSON.parse(json); if(m.type==='ui.event' && m.event.handlerId==='h1'){count++;render();}}};
})();
