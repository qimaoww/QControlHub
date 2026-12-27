import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { formatDiagnosticError, latencyCeiling, measurementOutput, tracePaths, throughputScale, recentMetric, pingDirections } from './analytics/measurement-reports.js';
import { networkDiagnosticError, diagnosticStatus } from './analytics/network-tools.js';
import { measurementText, validMeasurementIP } from './analytics/network-tools-privacy.js';
import { createReadCoordinator, readsAffectedByWrite } from './modules/read-coordinator.js';

for (const write of ['/network-diagnostics', '/network-diagnostics/ndg_one/stop', '/tasks/ndg_one/retry']) {
  const path = '/network-diagnostics?tool=ping&exclude_topology_probes=true';
  const calls = [];
  const reader = createReadCoordinator((url, {signal}) => new Promise(resolve => calls.push({url, signal, resolve})));
  const pending = reader.read(path);
  const metrics = reader.read('/metrics/node');
  await Promise.resolve();
  reader.invalidate(readsAffectedByWrite(write));
  const next = reader.read(path);
  await assert.rejects(pending, {name:'AbortError', intentionalCancellation:true});
  assert.ok(calls[0].signal.aborted && !calls[1].signal.aborted);
  calls[0].resolve(['obsolete']);
  calls[1].resolve(['sample']);
  calls[2].resolve(['latest']);
  assert.deepEqual(await metrics, ['sample']);
  assert.deepEqual(await next, ['latest']);
  assert.equal(reader.size(), 0);
}
for (const [ip, masked] of [['172.29.81.2','172.29.*.*'], ['fd42:7163:8181::3','fd42:****::3'], ['2001:0db8:abcd:1234:5678:90ab:cdef:4321','2001:****::4321']]) {
  assert.ok(validMeasurementIP(ip));
  assert.equal(measurementText(ip,true),masked);
  assert.equal(measurementText(ip,false),ip);
}
for (const ip of ['localhost','300.1.1.1','1.2','00.2.3.4','1::2::3','::1/path','fe80::1%eth0']) assert.ok(!validMeasurementIP(ip));
const examples = [
  ['peer edge.example.test [fd42::3]:5201 timed out at 12:30:59', 'peer edge.example.test [fd42:****::3]:5201 timed out at 12:30:59'],
  ['192.0.2.14:443 → 198.51.100.2/24', '192.0.*.*:443 → 198.51.*.*/24'],
  ['peer ::ffff:192.0.2.14. link [fe80::4%eth0]', 'peer 0:****::20e. link [fe80:****::4%eth0]'],
  ['router-1.example.net AS4809 v1.2.3.4', 'router-1.example.net AS4809 v1.2.3.4'],
];
for (const [original, expected] of examples) {
  assert.equal(measurementText(original,true),expected);
  assert.equal(measurementText(expected,true),expected);
  assert.equal(measurementText(original,false),original);
}
assert.equal(measurementText('peer.example.net',true),'peer.example.net');
const summary='测试节点：NextTrace 原始套接字权限不足';
const error={message:`${summary}\n诊断详情：\nconflict: ${summary}（请求 ID：req_example）`,requestID:'req_example'};
const shown=networkDiagnosticError(error);
assert.equal(shown.split(summary).length,2,'duplicate API cause remained');
assert.ok(shown.includes('conflict') && shown.includes('req_example'),'API identifiers were lost');
const distinct={...error,message:`${summary}\n诊断详情：\nbackend: permission denied（请求 ID：req_example）`};
assert.equal(networkDiagnosticError(distinct),distinct.message,'distinct backend evidence was hidden');
assert.equal(networkDiagnosticError({message:'Authorization: Bearer secret'}).includes('secret'),false,'feedback leaked credentials');
console.log('Diagnostic feedback removes only repeated API causes and preserves identifiers');

const client = {output:{intervals:[{sum:{start:0,end:1,bytes:400}}, {sum:{start:1,end:2,bytes:500}}]}};
const session = {id:'diag', request:{parameters:{tool:'iperf3',protocol:'udp'}},results:{'diag-server':{output:{intervals:[
  {sum:{start:1.002,end:2.001,bytes:490,jitter_ms:.123,lost_packets:1,packets:10,lost_percent:10}},
]}}}};
const samples = measurementOutput(session,client).intervals;
assert.equal(samples[0].sum.lost_packets,undefined);
assert.equal(samples[1].sum.bytes,500);
assert.equal(samples[1].sum.jitter_ms,.123);
assert.equal(samples[1].sum.lost_percent,10);
assert.equal(client.output.intervals[1].sum.lost_percent,undefined);
const routes = tracePaths([['192.0.2.3','192.0.2.4','192.0.2.3'].map((Address,index)=>({Address,TTL:1,Success:true,RTT:(index+1)*1e6}))],3);
assert.deepEqual(routes[0].paths.map(path=>path.times),[['1.00','—','3.00'],['—','2.00','—']]);

for (const [maxima, ceiling] of [
  [[.113,.349],.4], [[.08,.2,.342],.4], [[.20],.2], [[.00099],.001],
  [[null,NaN,Infinity,0],1], [[22.3],40], [[999],1000],
]) assert.equal(latencyCeiling(maxima),ceiling);
const styles = readFileSync(new URL('./analytics/theme-source.css',import.meta.url),'utf8');
const reader = styles.slice(styles.indexOf('/* Measurement reader:'));
assert.ok(reader.includes('.mr-latency-axis'));
assert.doesNotMatch(reader, /prefers-color-scheme\s*:\s*dark|--latency-(?:edge|band)|#(?:2563eb|60a5fa)|rgba?\(37,\s*99,\s*235/i);
console.log('Ping/MTR: shared latency scale and native light palette passed');

const scale = throughputScale([5000,4900],4950);
assert.deepEqual(throughputScale([5000,4900,5100],5000,scale),scale);
const expanded = throughputScale([5000,4900,6000],5300,scale);
assert.equal(expanded.min,scale.min);
assert.ok(expanded.max>=6000);
const udpSender = {output:{intervals:[{sum:{start:0,end:1,sender:true,jitter_ms:0,lost_packets:0,lost_percent:0}}]}};
const udpLive = {...session,state:'running',results:{}};
const unconfirmed = measurementOutput(udpLive,udpSender);
assert.equal(unconfirmed.receiver,undefined);
assert.equal(unconfirmed.intervals[0].sum.lost_percent,undefined);
assert.equal(unconfirmed.intervals[0].sum.jitter_ms,undefined);
const server = {id:'diag-server',state:'ready',output:{intervals:[{sum:{start:0,end:1,sender:false,jitter_ms:.21,lost_percent:0}}]}};
udpLive.results[server.id]=server;
assert.equal(measurementOutput(udpLive,udpSender).receiver.jitter_ms,.21);
assert.equal(measurementOutput(udpLive,udpSender).receiver.lost_percent,0);
assert.equal(diagnosticStatus(udpLive),'测量中');
server.stage='installing';
assert.equal(diagnosticStatus(udpLive),'安装中');
server.state='succeeded';
udpLive.state='succeeded';
assert.equal(diagnosticStatus(udpLive),'等待回收');
server.state='failed';
assert.equal(diagnosticStatus(udpLive),'回收失败');
server.cleaned=true;
assert.equal(diagnosticStatus(udpLive),'已完成');
assert.equal(diagnosticStatus({...udpLive,state:'running'}),'停止中');
assert.equal(diagnosticStatus({...udpLive,state:'preparing'}),'停止中');
assert.equal(diagnosticStatus({...udpLive,state:'failed'}),'测试失败');
assert.equal(diagnosticStatus({...udpLive,state:'canceled'}),'已停止');
assert.equal(diagnosticStatus({...udpLive,state:'running',request:{...udpLive.request,target_mode:'ip'}}),'测量中');
for (const [raw, summary] of [
  ['error - unable to receive parameters from client: Bad file descriptor', 'iperf3 服务端未能接收客户端测速参数；请检查两端所选网卡地址、网络连通性、端口防火墙及 iperf3 版本兼容'],
  ['unable to send parameters to server', 'iperf3 客户端未能向服务端发送测速参数；请检查两端所选网卡地址、网络连通性、端口防火墙及 iperf3 版本兼容'],
  ['control socket has closed unexpectedly', 'iperf3 控制连接意外中断；请检查两端网络稳定性和端口防火墙'],
  ['Unable to connect to server', 'iperf3 无法连接测速服务端；请检查目标端口、防火墙和两端网络连通性'],
]) {
  assert.equal(formatDiagnosticError('iperf3', raw), summary);
  assert.equal(formatDiagnosticError('iperf3', summary), summary);
  assert.equal(formatDiagnosticError('mtr', raw), raw);
}
const unknownError = 'peer gateway.example.test: read timeout';
assert.equal(formatDiagnosticError('iperf3', unknownError), unknownError);
assert.equal(recentMetric({...udpLive,results:{client:{id:'diag-client',output:{end:{sum_received:{bits_per_second:1234000000}}}}}}),'1,234.0 Mbit/s');
console.log('A.6 live measurements: stable scale, confirmed receiver statistics, cleanup and recent metrics passed');

for (const [tool,output] of [
  ['ping',{sent:5,received:0,reached:false,avg_ms:0,loss_percent:100}],
  ['mtr',{path_end:{reason:'max_hops'},stats:[{received:2,avg_ms:12.3}]}],
  ['mtr',{StopReason:{reason:'unreachable'},stats:[{received:2,avg_ms:12.3}]}],
]) {
  const session = {id:'ndg_case',state:'succeeded',request:{parameters:{tool}},results:{forward:{id:'ndg_case-forward',output}}};
  assert.equal(diagnosticStatus(session),'未到达');
  assert.equal(recentMetric(session),'未到达');
}
const segments = {id:'ndg_chain',state:'succeeded',request:{parameters:{tool:'ping'},nodes:[{name:'a'},{name:'b'},{name:'c'}],bidirectional:true},
  results:{r1:{id:'ndg_chain-r1',output:{received:3,avg_ms:12}},f0:{id:'ndg_chain-f0',output:{received:3,avg_ms:9}}}};
assert.equal(recentMetric(segments),'2 段');
assert.deepEqual(pingDirections(segments).map(row => [row.label,row.result?.output.avg_ms]),
  [['1 → 2',9],['2 → 1',undefined],['2 → 3',undefined],['3 → 2',12]]);
