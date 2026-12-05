import assert from 'node:assert/strict';
import { networkDiagnosticError } from './analytics/network-tools.js';
import { measurementText, validMeasurementIP } from './analytics/network-tools-privacy.js';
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
