import { assert } from "./assertions.mjs";

export function testSubStoreCardLayout() {
  const page = document.querySelector(".a-substore-page");
  const groups = page.querySelector(".a-substore-scopes");
  const nodes = page.querySelector(".a-substore-nodes");
  const toolbar = page.querySelector(".a-substore-toolbar");
  const stats = toolbar.querySelector(".a-summary-strip");
  const nodeFilters = nodes.querySelector(".a-substore-node-filters");
  const nodeActions = nodes.querySelector(".a-substore-node-actions");
  const touchTargets = matchMedia("(max-width: 640px), (pointer: coarse)").matches;
  assert.equal(groups.nextElementSibling, nodes, "同步组与同步节点没有分成两张卡");
  assert.equal(stats.children.length, 4, "缺少同步组统计状态");
  assert.equal(Math.round(stats.getBoundingClientRect().height), touchTargets ? 44 : 34, "统计条未保持单行齐高");
  if (touchTargets) {
    for (const control of stats.querySelectorAll("button")) {
      control.scrollIntoView({block:'nearest', inline:'center'});
      const { left, top, bottom, width, height } = control.getBoundingClientRect();
      assert.ok(width >= 44 && height >= 44, `同步组状态筛选按钮尺寸异常：${width}×${height}`);
      for (const y of [top + 1, bottom - 1]) {
        assert.equal(document.elementFromPoint(left + width / 2, y)?.closest('button'), control, '统计按钮边缘不可点击');
      }
      if (control.getAttribute("aria-pressed") === "true") {
        assert.ok(!getComputedStyle(control).boxShadow.includes("inset"), "移动端统计条激活项存在粗黑底边");
      }
    }
    stats.scrollLeft = 0;
    assert.notEqual(getComputedStyle(stats).maskImage, "none", "移动端统计条缺少横向渐隐");
  }
  assert.equal(nodeActions.parentElement, nodes.firstElementChild, "保存和同步未放在节点卡头部");
  assert.ok(!toolbar.querySelector("label") && !nodeFilters.querySelector("label"), "筛选器仍含浮动标签");
  assert.equal(getComputedStyle(nodeFilters.querySelector("input")).height, touchTargets ? "44px" : "32px", "节点筛选条高度错误");
  assert.ok(document.documentElement.scrollWidth <= innerWidth, "订阅同步页面横向溢出");

  const current = groups.querySelector("tbody tr:has([aria-current=true])");
  const inactive = groups.querySelector("tbody tr:not(:has([aria-current=true]))");
  assert.ok(current && inactive, "同步组缺少选中和未选中状态");
  for (const cell of groups.querySelectorAll('td[data-column="状态"]')) {
    assert.ok(cell.scrollWidth <= cell.clientWidth + 1, "同步状态超出列宽");
  }
  const selected = getComputedStyle(current);
  const unselected = getComputedStyle(inactive);
  assert.notEqual(selected.backgroundColor, unselected.backgroundColor, "缺少当前同步组高亮");
  assert.equal(selected.boxShadow, "none", "同步组仍使用沿圆角弯曲的阴影");
  const receipt = current.querySelector(".a-substore-receipt");
  assert.ok(receipt && getComputedStyle(receipt).borderTopWidth === "0px", "最近同步时间仍有输入框边框");
  const desktop = selected.display === "table-row";
  if (desktop) assert.equal(current.getBoundingClientRect().height, 46, "同步组行高偏离 46px");
  else for (const side of ["Top", "Right", "Bottom", "Left"]) {
    assert.equal(selected[`border${side}Width`], "1px", "选中同步组缺少完整描边");
    assert.equal(selected[`border${side}Color`], selected.borderTopColor, "选中同步组四边描边不一致");
    assert.equal(selected[`border${side}Color`], unselected[`border${side}Color`], "选中同步组不应加深边框");
  }
  for (const row of nodes.querySelectorAll("tbody tr")) {
    const frame = row.getBoundingClientRect();
    const engine = row.querySelector(".a-substore-engine");
    assert.equal(getComputedStyle(engine.parentElement).flexDirection, "row", "内核与入站未同行");
    assert.equal(getComputedStyle(engine, "::before").content, "none", "内核芯片含状态圆点");
    const ready = row.querySelector(".a-status-badge.ok");
    if (ready) {
      assert.equal(ready.getBoundingClientRect().height, 22, "可同步状态未使用 22px 微胶囊");
      if (desktop) assert.equal(frame.height, 48, "普通同步节点未保持 48px 行高");
    }
    for (const control of row.querySelectorAll("input,select,button")) {
      const box = control.getBoundingClientRect();
      assert.ok(box.left >= frame.left - 1 && box.right <= frame.right + 1, "同步参数溢出所属记录");
    }
  }
}
