import assert from 'node:assert/strict';
import { networkDiagnosticError } from './analytics/network-tools.js';
import { measurementAddress, validMeasurementIP } from './analytics/network-tools-privacy.js';
for (const [ip, masked] of [['172.29.81.2','172.29.*.*'], ['fd42:7163:8181::3','fd42:****::3'], ['2001:0db8:abcd:1234:5678:90ab:cdef:4321','2001:****::4321']]) {
  assert.ok(validMeasurementIP(ip));
  assert.equal(measurementAddress(ip,true),masked);
  assert.equal(measurementAddress(ip,false),ip);
}
for (const ip of ['localhost','300.1.1.1','1.2','00.2.3.4','1::2::3','::1/path','fe80::1%eth0']) assert.ok(!validMeasurementIP(ip));
const summary='测试节点：NextTrace 原始套接字权限不足';
const error={message:`${summary}\n诊断详情：\nconflict: ${summary}（请求 ID：req_example）`,requestID:'req_example'};
const shown=networkDiagnosticError(error);
assert.equal(shown.split(summary).length,2,'duplicate API cause remained');
assert.ok(shown.includes('conflict') && shown.includes('req_example'),'API identifiers were lost');
const distinct={...error,message:`${summary}\n诊断详情：\nbackend: permission denied（请求 ID：req_example）`};
assert.equal(networkDiagnosticError(distinct),distinct.message,'distinct backend evidence was hidden');
assert.equal(networkDiagnosticError({message:'Authorization: Bearer secret'}).includes('secret'),false,'feedback leaked credentials');
console.log('Diagnostic feedback removes only repeated API causes and preserves identifiers');
