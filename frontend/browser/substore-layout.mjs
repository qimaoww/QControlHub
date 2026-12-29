import { assert, resizeViewport, waitFor } from "./assertions.mjs";

export async function testSubStorePagination(fixture) {
  const card = document.querySelector(".a-substore-nodes");
  const rows = () => [...card.querySelectorAll("tbody tr[data-refresh-key]")];
  const id = row => JSON.parse(row.dataset.refreshKey)[3];
  const find = number => rows().find(row => id(row) === `cfg_${number}`);
  const next = () => card.querySelector(".a-pagination:not([hidden]) button:last-child");
  const save = card.querySelector('[aria-label="保存所选节点"]');
  const sync = card.querySelector(".a-substore-node-actions button:last-child");
  const search = card.querySelector('[name="search"]');
  function filter(term) {
    search.value = term;
    search.dispatchEvent(new Event("input", { bubbles: true }));
  }
  await document.fonts.ready;
  await waitFor(() => fixture.preferences.values.substore.agent === "", "stale node preference was not cleared");
  await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  const initialSize = [innerWidth, innerHeight];
  if (window.__resizeSmokeViewport) {
    await resizeViewport(1920, 1080);
    const capacity = rows().length;
    assert.ok(capacity > 6, "tall desktop still limits the list to six profiles");
    assert.ok(card.getBoundingClientRect().bottom <= innerHeight, "node pager below the desktop viewport");
    const groups = document.querySelector('[name="source-search"]');
    groups.value = "我的 URL";
    groups.dispatchEvent(new Event("input", { bubbles: true }));
    await waitFor(() => rows().length > capacity, "filtering groups did not recover available height");
    groups.value = "";
    groups.dispatchEvent(new Event("input", { bubbles: true }));
    await waitFor(() => rows().length === capacity, "clearing the group filter did not restore capacity");
  } else if (getComputedStyle(rows()[0]).display === "grid") {
    assert.equal(rows().length, 6, "compact cards should remain paged");
  }
  assert.ok(sync.disabled, "a missing IPv6 address remains syncable");
  const name = find(2).querySelector('[name="name"]');
  name.value = "跨页草稿";
  name.dispatchEvent(new Event("input", { bubbles: true }));
  assert.ok(save.disabled, "unavailable address can be saved from another page");
  if (!find(8)) next().click();
  const address = find(8).querySelector('[name="address"]');
  assert.equal(address.value, "ipv6", "lost the unavailable family");
  assert.ok(address.selectedOptions[0].disabled && address.selectedOptions[0].text.includes("不可用"));
  const label = address.querySelector("selectedcontent");
  assert.ok(label.clientWidth > 0 && label.scrollWidth <= label.clientWidth + 1, "unavailable address is clipped");
  if (window.__resizeSmokeViewport) {
    const editor = find(8).querySelector('[name="name"]');
    editor.focus();
    editor.setSelectionRange(1, 3);
    for (const [width, height] of [[3840, 2160], [1280, 720], [882, 900], [715, 900], initialSize]) {
      await resizeViewport(width, height);
      assert.equal(document.activeElement, editor, "resizing lost the focused profile");
      assert.equal(editor.selectionEnd, 3, "resizing lost the text selection");
      assert.ok(label.clientWidth > 0 && label.scrollWidth <= label.clientWidth + 1, `address clipped at ${width}`);
      if (width === 3840) assert.ok(rows().length > 24, "large screen did not gain rows");
    }
  }
  address.value = "ipv4";
  address.dispatchEvent(new Event("change", { bubbles: true }));
  assert.ok(!save.disabled && find(8).querySelector(".a-status-badge.ok"), "address repair did not unlock saving");
  filter("tcp");
  assert.equal(id(rows()[0]), "cfg_2", "search skipped the first matching profile");
  filter("");
  assert.equal(find(2).querySelector('[name="name"]').value, "跨页草稿");
  const seen = [];
  while (true) {
    seen.push(...rows().map(id));
    if (next().disabled) break;
    assert.ok(seen.length < 47, "pager failed to advance");
    next().click();
  }
  assert.equal(new Set(seen).size, 47);
  assert.equal(seen.length, 47);
  assert.equal(id(rows().at(-1)), "cfg_47");
  find(47).querySelector('[name="selected"]').click();
  save.click();
  await waitFor(() => !save.hasAttribute("aria-busy"), "cross-page save did not settle");
  const saved = fixture.selections.get("url-group");
  assert.equal(saved.length, 7);
  assert.equal(saved.find(item => item.config_id === "cfg_2").custom_name, "跨页草稿");
  assert.equal(saved.find(item => item.config_id === "cfg_8").address_mode, "ipv4");
  assert.ok(find(47)?.querySelector('[name="selected"]').checked, "save readback lost the last page");
  assert.ok(!sync.disabled, "address repair did not unlock sync after save");
  sync.click();
  await waitFor(() => !sync.hasAttribute("aria-busy"), "sync did not settle");
  assert.equal(fixture.calls.find(call => call.path === "/substore-sync/run").input.target_id, "url-group");
  assert.ok(find(47), "sync readback lost the last page");
  const agent = card.querySelector('[name="agent"]');
  agent.value = "shared";
  agent.dispatchEvent(new Event("change", { bubbles: true }));
  assert.equal(id(rows()[0]), "cfg_1", "node filter inherited the last page");
  agent.value = "";
  agent.dispatchEvent(new Event("change", { bubbles: true }));
  next().click();
  const target = card.querySelector('[name="target"]');
  target.value = "mihomo-group";
  target.dispatchEvent(new Event("change", { bubbles: true }));
  await waitFor(() => target.value === "mihomo-group", "group switch failed");
  assert.equal(id(rows()[0]), "cfg_1", "new target inherited the old page");
  assert.ok(!card.querySelector(":checked[name=selected]"), "selection leaked across groups");
}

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
