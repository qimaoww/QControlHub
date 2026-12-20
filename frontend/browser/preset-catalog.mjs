import { toast } from './assertions.mjs';
import { assert, waitFor } from "./config-fixture.mjs";
import { createPresetEditor } from "./preset-controls.mjs";

// Round-trip the backend-generated catalog through the actual native editor.
export async function testPresetCatalogRuntime(catalog) {
  const covered=new Set();
  const cases=[...catalog,...catalog.filter(entry=>entry.engine==='xray'&&entry.plan.transport==='xhttp'||entry.protocol.key==='socks').map(entry=>({...entry,shared:true}))];
  for(const actual of cases) {
    const certificate={id:'crt_fixture',name:'面板证书',domains:['tls.example.test'],source:'import',owned:true,version:1,not_after:'2099-01-01T00:00:00Z'};
    // Installed cores open the chain editor (covered by testForwardChain).
    // First install still creates a single forward through the preset form.
    const test = await createPresetEditor(actual.engine, {
      protocol: actual.protocol.key, shared: actual.shared, certificates: [certificate],
      missing: actual.protocol.port_forward,
    });
    const {form,control,edit,open,save}=test;
    covered.add(actual.engine);
    try {
      await open('add');
      const generationLabels = [...form().querySelectorAll('button[aria-label^="生成"]')].map(control=>control.getAttribute('aria-label'));
      assert(new Set(generationLabels).size===generationLabels.length,'duplicate generation actions for the same key pair');
      if(actual.plan.reality_enabled) {
        assert(control('reality_server_name').value===''&&!control('reality_server_name').hasAttribute('list')&&control('reality_server_name').required,'new Reality SNI must be an empty required free-text field');
        edit('reality_server_name','reality.example.test');
      }
      if(actual.protocol.snell_version) {
        assert(Boolean(actual.protocol.credential_hint)&&form().textContent.includes(actual.protocol.credential_hint),'Snell input requirements did not come from the catalog');
        assert(!control('snell_version')&&!control('snell_mode')&&!control('snell_obfs_mode')&&!control('snell_shadow_tls_version'),'fixed Snell identity exposed as editable fields');
        assert(Boolean(control('snell_shadow_tls_password'))===Boolean(actual.protocol.snell_shadow_tls),'Snell carrier fields do not match the preset');
        assert(!control('tls_server_name')&&!control('certificate_path'),'native Snell requires unrelated TLS configuration');
        edit('snell_udp',false);edit('snell_reuse',false);
      }
      if(actual.protocol.key==='socks') {
        assert(control('username').required&&control('credential').required,'SOCKS5 credentials must be required');
        assert(!control('tls_enabled')&&!control('transport'),'SOCKS5 exposed unsupported security or transport controls');
        edit('username','socks-edited');edit('credential','socks-password-edited');
      }
      if(actual.protocol.port_forward) {
        const network = control('network');
        assert(network instanceof HTMLSelectElement && network.value === 'tcp', 'forwarding network must default to TCP');
        assert([...network.options].map(option=>option.textContent).join('/') === 'TCP/UDP/TCP + UDP', 'forwarding network choices disagree with the catalog');
        assert(![...form().querySelectorAll('button')].some(button=>button.textContent==='重新生成凭据' && button.checkVisibility()), 'port forwarding exposed credential regeneration');
        edit('target_address','127.0.0.1');edit('target_port',8080);
      }
      if(['vless-xhttp-five','vless-xhttp-tls-reality','vless-xhttp-reality-tls'].includes(actual.protocol.key)) { edit('tls_server_name','tls.example.test');edit('reality_server_name','reality.example.test');edit('certificate_path','/etc/qcontrolhub/tls/test.crt');edit('private_key_path','/etc/qcontrolhub/tls/test.key'); }
      if(actual.protocol.supports_managed_tls) {
        assert(control('tls_mode').value==='caddy'&&control('tls_public_port').value==='443','managed TLS defaults lost');
        assert(control('listen').value==='127.0.0.1'&&control('listen').readOnly,'managed backend is not loopback');
        assert(control('tls_server_name').required&&!control('tls_server_name').checkValidity(),'managed domain is not required');
        assert(control('tls_acme_email').disabled&&control('panel_certificate_id').required,'new proxy must use a panel certificate');
        await waitFor(()=>control('panel_certificate_id').options.length>1,'panel certificate catalog did not load');
        edit('panel_certificate_id',certificate.id);
        edit('tls_server_name','tls.example.test');
        assert(form().checkValidity()&&form().textContent.includes(`tls.example.test:443${control('transport_path').value}`),'domain-only Caddy flow or route is invalid');
        edit('tls_mode','native');
        assert(control('tls_mode').closest('details').open&&!control('certificate_path').disabled&&control('listen').value==='0.0.0.0','native TLS fields were not revealed');
        edit('tls_mode','caddy');
        assert(control('listen').value==='127.0.0.1'&&control('certificate_path').disabled,'Caddy retained native fields');
        edit('tls_acme_email','certs@example.test');edit('tls_public_port','8443');
        const proxyMode=actual.plan.transport==='http'?'external':'nginx',automatic=['vless-ws-tls','vless-xhttp-tls'].includes(actual.protocol.key);
        edit('tls_mode',proxyMode);
        assert(control('tls_acme_email').disabled,'panel certificate unexpectedly needs node ACME');
        assert(control('certificate_path').disabled&&control('private_key_path').disabled,'proxy certificate paths remain enabled');
        assert(form().textContent.includes(proxyMode==='external'?'自行配置':'使用面板证书'),'provider guidance does not follow selected TLS mode');
        const version=test.saved().version;
        test.portConflict='tls_public_port';test.submit('deploy');
        await waitFor(()=>!test.root.hasAttribute('aria-busy')&&toast('草稿已保留'),'public port conflict blocked retry');
        assert(test.saved().version===version&&test.writes.length===0&&control('tls_mode').value===proxyMode&&control('tls_public_port').value==='8443'&&control('tls_server_name').value==='tls.example.test','public port conflict lost draft or changed saved version');
        assert(document.activeElement===control('tls_public_port'),'HTTPS port conflict did not focus its field');
        test.portConflict='';
      }
      if(actual.engine==='sing-box') {
        if(control('transport_host')&&!control('transport_host').disabled)edit('transport_host','http.example.test');
        if(actual.plan.transport==='http')edit('transport_http_method','POST');
        if(actual.plan.tls_enabled) {
          edit('tls_server_name','tls.example.test');
          edit('tls_alpn',actual.plan.transport==='http'?'h2':['quic'].includes(actual.plan.transport)||['tuic','hysteria2'].includes(actual.protocol.key)?'h3':'http/1.1');
        }
      }
      const crossCoreWS=['xray','mihomo'].includes(actual.engine)&&['vmess','trojan'].includes(actual.protocol.key);
      if(crossCoreWS) {
        edit('transport','websocket');edit('transport_path','/custom-ws');edit('tls_server_name','tls.example.test');edit('transport_host','host.example.test');
        if(actual.engine==='xray')edit('tls_alpn','http/1.1');
        assert(control('transport_host').labels.length&&control('tls_server_name').labels.length,'WS routing fields need labels');
      }
      if(control('certificate_path')?.required)edit('certificate_path','/etc/qcontrolhub/tls/server.crt');
      if(control('private_key_path')?.required)edit('private_key_path','/etc/qcontrolhub/tls/server.key');
      if(actual.plan.transport!=='xhttp') {
        edit('client_address','edge.example.test');edit('client_port',34443);
        if(control('client_host')&&!control('client_host').disabled)edit('client_host',control('transport_host')?.value||'host.example.test');
        if(control('tls_client_alpn')&&!control('tls_client_alpn').disabled)edit('tls_client_alpn','http/1.1');
      }
      const saved=await save();
      if(actual.plan.transport!=='xhttp')assert(saved.client_address==='edge.example.test'&&saved.client_port===34443&&control('client_address').value==='edge.example.test'&&control('client_port').value==='34443','client dial options lost on save/reopen');
      assert(saved.protocol===actual.protocol.key,'catalog submitted a different protocol');
      if(actual.protocol.port_forward) {
        assert(test.submissions()[0].install_if_missing, 'first forward did not request core installation');
        assert(saved.network === 'tcp' && control('network').value === 'tcp', 'TCP did not round-trip');
        for (const network of ['udp','tcp,udp']) {
          edit('network', network);
          const changed = await save();
          assert(changed.network === network && control('network').value === network, 'forwarding network changed after save');
        }
      }
      if(actual.protocol.snell_version) {
        assert(test.row(saved.tag).textContent.includes(actual.protocol.name),'Snell row exposes an internal protocol key');
        assert(saved.snell_version===actual.protocol.snell_version&&saved.snell_mode===(actual.protocol.snell_mode||''),'Snell version/mode changed during save');
        assert(saved.snell_obfs_mode===(actual.protocol.snell_shadow_tls?'shadow-tls':'none')&&saved.snell_shadow_tls_version===(actual.protocol.snell_shadow_tls?3:0),'Snell carrier changed during save');
        assert(!saved.snell_udp&&!saved.snell_reuse&&!control('snell_udp').checked&&!control('snell_reuse').checked,'disabled UDP/reuse lost during save or refill');
      }
      if(actual.protocol.key==='socks') {
        assert(saved.username==='socks-edited'&&saved.credential==='socks-password-edited','SOCKS5 credentials changed during save');
        assert(control('username').value===saved.username&&control('credential').value===saved.credential,'SOCKS5 credentials missing on reopen');
      }

      if(crossCoreWS) {
        assert(saved.transport==='websocket'&&saved.transport_path==='/custom-ws'&&saved.tls_server_name==='tls.example.test'&&saved.transport_host==='host.example.test','WS save conflated independent routing');
        assert(control('tls_server_name').value===saved.tls_server_name&&control('transport_host').value===saved.transport_host,'WS reopen lost SNI/Host');
        if(actual.engine==='xray')assert(control('tls_alpn').value==='http/1.1','Xray WS lost ALPN');
        const host=control('transport_host');host.closest('details').open=true;host.scrollIntoView({block:'center',behavior:'instant'});
        const rect=host.getBoundingClientRect();assert(document.elementFromPoint(rect.x+rect.width/2,rect.y+rect.height/2)===host,'save controls obstruct WS Host');
        edit('transport','grpc');assert(control('transport_host').disabled,'gRPC retained WS Host');
        edit('transport','websocket');assert(!control('transport_host').disabled&&control('transport_host').value===saved.transport_host,'transport switch erased WS Host draft');
      }
      if(actual.engine==='sing-box') {
        assert(saved.transport===actual.plan.transport,'native transport changed during save');
        if(actual.protocol.supports_managed_tls)assert(saved.tls_mode===(actual.plan.transport==='http'?'external':'nginx')&&!saved.tls_acme_email&&saved.tls_public_port===8443&&saved.listen==='127.0.0.1'&&control('tls_public_port').value==='8443','managed TLS lost provider/public port on reopen');
        if(actual.plan.tls_enabled)assert(saved.tls_server_name==='tls.example.test'&&control('tls_server_name').value===saved.tls_server_name&&control('tls_alpn').value===saved.tls_alpn,'native TLS values lost on reopen');
        if(control('transport_host')&&!control('transport_host').disabled)assert(saved.transport_host==='http.example.test'&&control('transport_host').value===saved.transport_host,'HTTP Host was conflated with TLS SNI');
        if(saved.transport==='http')assert(saved.transport_http_method==='POST'&&control('transport_http_method').value==='POST','HTTP Method lost on reopen');
        if(['raw','quic'].includes(saved.transport))assert(saved.transport_path===''&&saved.transport_host==='','irrelevant transport fields survived');
        if(actual.protocol.key==='vless-http2-reality')assert(saved.flow===''&&saved.reality_enabled,'H2 Reality carried Vision flow');
      }
      if(actual.engine==='xray'&&actual.plan.transport==='xhttp') {
        assert(!control('transport_host').disabled,'XHTTP Host disabled by HTTP-only visibility');
        edit('client_address','2001:db8::10');edit('client_port','8443');edit('client_host','http.example.test');edit('xhttp_mode','packet-up');
        const group=['vless-xhttp-five','vless-xhttp-tls-reality','vless-xhttp-reality-tls'].includes(actual.protocol.key);
        if(group) {edit('xhttp_tls_address','cdn.example.test');edit('xhttp_tls_client_port','443');edit('xhttp_tls_host','tls.example.test');}
        else {
          const tls=actual.protocol.key==='vless-xhttp-tls';
          const extra={xmux:{maxConnections:0,maxConcurrency:'4-8'},downloadSettings:{address:'203.0.113.20',port:443,network:'xhttp',security:tls?'tls':'reality',sockopt:{tcpKeepAliveIdle:25},
            [tls?'tlsSettings':'realitySettings']:{serverName:tls?control('tls_server_name').value:control('reality_server_name').value},xhttpSettings:{path:control('transport_path').value,host:'download.example.test',mode:'auto',extra:{xmux:{maxConnections:0,maxConcurrency:8}}}}};
          edit('xhttp_extra',JSON.stringify(extra));
          assert(control('xhttp_split').checked&&control('xhttp_download_address').value==='203.0.113.20','pasted downloadSettings did not hydrate controls');
          [...form().querySelectorAll('button')].find(button=>button.textContent==='交换上传与下载地址').click();
          assert(control('client_address').value==='203.0.113.20'&&control('xhttp_download_address').value==='2001:db8::10','IPv6 exchange failed');
        }
        const changed=await save();
        assert(changed.xhttp_mode==='packet-up'&&control('xhttp_mode').value==='packet-up'&&changed.client_host==='http.example.test','XHTTP client values lost on reopen');
        if(group)assert(control('xhttp_tls_address').value==='cdn.example.test'&&changed.xhttp_tls_client_port===443&&changed.xhttp_tls_host==='tls.example.test'&&changed.certificate_path,`group ${actual.protocol.key}: TLS=${control('xhttp_tls_address').value}, port=${changed.xhttp_tls_client_port}, host=${changed.xhttp_tls_host}, certificate=${Boolean(changed.certificate_path)}`);
        else {
          const download=JSON.parse(changed.xhttp_extra).downloadSettings;
          assert(download.sockopt.tcpKeepAliveIdle===25&&download.xhttpSettings.extra.xmux.maxConcurrency===8&&download.address==='2001:db8::10','raw nested download parameters lost');
          edit('xhttp_split',false);const unsplit=await save();
          assert(!JSON.parse(unsplit.xhttp_extra).downloadSettings,'explicit split disable retained old download');
        }
      }
    } finally {test.dispose();}
  }
  assert(covered.size===4&&catalog.length>=33,'not all backend engine presets were covered');
}
