// 脱敏信息与操作状态只在当前管理会话内保存。
const cookiePool = (() => {
  const tr = (zh,en) => LANG === 'en' ? en : zh;
  const esc = s => escapeHtml(String(s ?? ''));
  const root = () => currentPage==='cookies'?document.querySelector('#cookieManager'):null;
  const el = selector => root()?.querySelector(selector);
  const label = a => a.email || a.label || tr('未命名账号','Unnamed account');
  const svg = path => `<svg aria-hidden="true" width="17" height="17" viewBox="0 0 24 24" stroke="currentColor" stroke-width="1.8" fill="none" stroke-linecap="round" stroke-linejoin="round">${path}</svg>`;
  const icons = {
    plus:svg('<path d="M5 12h14M12 5v14"/>'),
    refresh:svg('<path d="M20 6v5h-5M4 18v-5h5M19 10a7.5 7.5 0 0 0-13-3M5 14a7.5 7.5 0 0 0 13 3"/>'),
    search:svg('<circle cx="10.5" cy="10.5" r="6.5"/><path d="m16 16 5 5"/>'),
    edit:svg('<path d="m15 5 4 4M4 20l4.5-1L20 7.5a2.8 2.8 0 0 0-4-4L4.5 15Z"/>'),
    close:svg('<path d="m6 6 12 12m0-12L6 18"/>'),
  };
  const duplicateEmails=new Set();
  const rows=new Map(), selected=new Set(), pending=new Map(), results=new Map();
  const pool=new Map(), routes=new Map(), versions=new Map();
  const filter={q:'',tab:'all',route:'',sort:'id'};
  let queue=[], running=0, batch=null, generation=0, syncID=0, syncTime=0, version=0;
  let visible=[], savedTop=0, syncing=false, syncError='', loaded=false;
  const title = action => ({
    email:tr('补全邮箱','Identify email'), check:tr('检测','Check'), rotate:tr('保活','Renew'), enable:tr('启用','Enable'),
    disable:tr('停用','Disable'), edit:tr('编辑','Edit'), delete:tr('删除','Delete'),
    replace:tr('更新 Cookie','Replace cookie'), add:tr('导入 Cookie','Import cookie'),
  })[action];
  const tabs = () => ({
    all:tr('全部','All'), enabled:tr('已启用','Enabled'), attention:tr('需关注','Attention'),
    missing:tr('待识别邮箱','Missing email'), unknown:tr('待检测','Unchecked'), disabled:tr('已停用','Disabled'),
  });
  const isOn = a => a.status==='enabled';
  const needsReview = a => duplicateEmails.has(a.email) || a.fail_count>0 || a.rotation==='rejected' || !a.has_osid || !a.has_1psidts;
  const matches = (a,key) => ({
    all:true, enabled:isOn(a), attention:needsReview(a), missing:!a.email, unknown:a.health==='unknown', disabled:!isOn(a),
  })[key];
  const routeTitle = a => !a.proxy_id ? tr('自动分配','Automatic') :
    `#${a.proxy_id} ${routes.get(a.proxy_id)?.name || a.proxy_name || ''}`.trim();
  function health(a) {
    if (a.fail_count) return ['bad',tr('鉴权异常','Auth failed'),tr(`连续失败 ${a.fail_count} 次`,`${a.fail_count} failures`)];
    if (a.rotation==='rejected') return ['warn',tr('续期被拒','Renewal refused'),tr('需复检登录态','Check sign-in')];
    if (!a.has_osid || !a.has_1psidts) return ['warn',tr('缺少关键项','Missing cookie'),!a.has_osid?'OSID':'__Secure-1PSIDTS'];
    if (a.health==='unknown') return ['neutral',tr('待检测','Unchecked'),tr('尚未成功','No success yet')];
    return ['good',tr('无异常记录','No errors'),tr('最近无鉴权失败','No auth failures')];
  }
  const date = sec => sec ? new Date(sec*1000).toLocaleString(LANG==='en'?'en-GB':'zh-CN',{hour12:false}) : '—';
  const clock = sec => new Date(sec*1000).toTimeString().slice(0,8);
  const shortDate = sec => {
    if (!sec) return tr('暂无记录','No record');
    const d=new Date(sec*1000);
    return d.toDateString()===new Date().toDateString()?clock(sec):`${d.getMonth()+1}/${d.getDate()} ${clock(sec).slice(0,5)}`;
  };
  function routeState(a) {
    if (!a.proxy_id) return tr('未绑定','Unbound');
    return ({
      ready:tr('有余量','Available'), trial:tr('可试用','Trial available'), probing:tr('试用中','Trial running'),
      rpm:tr('分钟已满','Minute limit'),rph:tr('小时已满','Hourly limit'),concurrent:tr('并发已满','Busy'),
      cooling:tr('冷却中','Cooling'),disabled:tr('出口停用','Disabled'),manual:tr('待重置','Reset required'),
    })[routes.get(a.proxy_id)?.state] || tr('状态未知','Unknown');
  }
  function limited(a) {
    const state=routes.get(a.proxy_id)?.state;
    return a.proxy_id && state && !['ready','trial'].includes(state);
  }
  function view() {
    return `<section class="panel page-fill cp" id="cookieManager" aria-label="${tr('账号管理','Account manager')}">
      <div class="cp-head">
        <h2>${tr('账号管理','Accounts')} <span id="cpCount"></span></h2>
        <div class="cp-right">
          <span id="cpStamp"></span>
          <button class="cp-btn" data-action="sync">${icons.refresh}${tr('同步状态','Refresh')}</button>
          <button class="cp-btn" data-action="importMany">${tr('批量导入','Bulk import')}</button>
          <button class="cp-btn cp-main" data-action="add">${icons.plus}${title('add')}</button>
        </div>
      </div>
      <div class="cp-tabs">${Object.entries(tabs()).map(([k,v]) =>
        `<button data-tab="${k}">${v} <span>0</span></button>`).join('')}</div>
      <div class="cp-tools">
        <label class="cp-query">${icons.search}<input type="search" id="cpQuery" autocomplete="off"
          placeholder="${tr('搜索邮箱、标签、ID、备注或出口','Search email, label, ID, note or proxy')}" aria-label="${tr('搜索账号','Search accounts')}"></label>
        <select id="cpRoute" aria-label="${tr('筛选出口','Filter by proxy')}"></select>
        <select id="cpSort" aria-label="${tr('排序','Sort')}">
          <option value="id">${tr('按账号 ID','Account ID')}</option>
          <option value="new">${tr('最新导入','Newest first')}</option>
          <option value="recent">${tr('最近成功','Latest success')}</option>
          <option value="fail">${tr('失败次数最多','Most failures')}</option>
        </select>
      </div>
      <div id="cpBanner" role="alert" hidden></div>
      <div class="cp-list" tabindex="0" aria-label="${tr('账号列表','Accounts')}">
        <table>
          <colgroup><col class="cp-sel"><col><col class="cp-health"><col class="cp-route"><col class="cp-last"><col class="cp-actions"></colgroup>
          <thead><tr>
            <th><input id="cpAll" type="checkbox" aria-label="${tr('全选筛选结果','Select all results')}"></th>
            <th>${tr('邮箱 / 标签 / 备注','Email / Label / Note')}</th><th>${tr('账号状态','Status')}</th>
            <th>${tr('绑定出口','Proxy')}</th><th>${tr('最近成功 / 操作','Success / Action')}</th>
            <th>${tr('操作','Actions')}</th>
          </tr></thead>
          <tbody></tbody>
        </table>
        <div id="cpEmpty" class="empty" hidden></div>
      </div>
      <div class="cp-footer">
        <div id="cpSelection">
          <span id="cpCountText"></span><b id="cpChosen" hidden></b>
          <button hidden class="cp-text" data-action="fillEmails"></button>
          ${['email','check','rotate','enable','disable'].map(k=>`<button hidden class="cp-text" data-batch="${k}">${title(k)}</button>`).join('')}
          <button hidden class="cp-text" data-action="unselect">${tr('取消选择','Clear')}</button>
        </div>
        <div id="cpJobs" role="status" aria-live="polite">
          <span id="cpProgress"></span>
          <button class="cp-text bad" data-action="failures" hidden></button>
          <span id="cpCancelled" hidden></span>
          <button class="cp-text" data-action="stop" hidden>${tr('停止排队','Stop queue')}</button>
          <button class="cp-text" data-action="dismiss" aria-label="${tr('关闭进度','Dismiss')}" hidden>${icons.close}</button>
        </div>
      </div>
    </section>`;
  }

  // 旧的同步结果不能覆盖其间完成的操作，或重新显示刚删除的账号。
  async function request(path,method='GET',body) {
    const session=generation;
    const r=await fetch('api/'+path,{method,credentials:'include',cache:'no-store',
      headers:{'Content-Type':'application/json'},body:body===undefined?undefined:JSON.stringify(body)});
    if (r.status===401 && session===generation) renderLogin();
    const data=await r.json().catch(()=>null);
    if (!r.ok || !data || data.error) {
      const message = data?.existing_id ? tr(`账号已存在于 #${data.existing_id}，请在原账号中更新 Cookie`,`Already imported as #${data.existing_id}. Update that account instead.`)
        : data?.code==='identity_mismatch' ? tr(data.error,'The account does not match. Check the selected account index.')
        : data?.code==='email_unverified' ? tr(data.error,'Unable to verify the email. Original credentials kept.')
        : t(data?.error || `HTTP ${r.status}`);
      throw new Error(message);
    }
    return data;
  }
  async function sync() {
    const seq=++syncID, start=version;
    syncing=true;
    syncError='';
    header();
    try {
      const [data,usage]=await Promise.all([request('cookies'),request('usage').catch(()=>null)]);
      if (seq!==syncID) return;
      if (!Array.isArray(data.items)) throw new Error(tr('账号数据格式错误','Invalid account data'));
      const ids=new Set(data.items.map(a=>a.id));
      for (const id of pool.keys()) {
        if (!ids.has(id) && !pending.has(id) && !(versions.get(id)>start)) remove(id);
      }
      for (const a of data.items) {
        if (!pending.has(a.id) && !(versions.get(a.id)>start)) pool.set(a.id,a);
      }
      if (usage?.items) {
        routes.clear();
        for (const u of usage.items) if (u.proxy_id) routes.set(u.proxy_id,u);
      } else syncError=tr('出口状态同步失败，请稍后重试。','Could not update proxy data. Try again later.');
      loaded=true;
      syncTime=Date.now()/1000;
      if (root()) { routeOptions(); reconcile(true); }
    } catch(e) {
      if (seq===syncID) syncError=tr('同步失败，请稍后重试。','Refresh failed. ')+e.message;
    } finally {
      if (seq===syncID) { syncing=false; header(); }
    }
  }
  function routeOptions() {
    const control=el('#cpRoute');
    const names=new Map();
    for (const a of pool.values()) if (a.proxy_id) names.set(a.proxy_id,routeTitle(a));
    control.innerHTML=[['',tr('全部出口','All proxies')],['busy',tr('出口受限','Unavailable proxies')],['0',tr('未绑定','Unbound')],
      ...[...names].sort((a,b)=>a[0]-b[0])].map(([k,v])=>`<option value="${k}">${esc(v)}</option>`).join('');
    control.value=filter.route;
    if (control.selectedIndex<0) control.value=filter.route='';
  }
  function header() {
    if (!root()) return;
    const accounts=[...pool.values()];
    for (const button of root().querySelectorAll('[data-tab]')) {
      button.setAttribute('aria-pressed',button.dataset.tab===filter.tab);
      button.querySelector('span').textContent=accounts.filter(a=>matches(a,button.dataset.tab)).length;
    }
    const enabled=accounts.filter(isOn).length;
    el('#cpCount').textContent=tr(`${enabled} / ${accounts.length} 已启用`,`${enabled} / ${accounts.length} enabled`);
    el('#cpStamp').textContent=syncing?tr('同步中…','Refreshing…'):syncTime?tr('上次同步 ','Last synced ')+clock(syncTime):'';
    el('[data-action=sync]').disabled=syncing;
    el('#cpBanner').hidden=!syncError;
    el('#cpBanner').textContent=syncError;
    if (!loaded && !syncing && syncError) el('#cpEmpty').innerHTML=`<button class="cp-text" data-action="sync">${tr('重新加载','Retry')}</button>`;
    const total=document.querySelector('#sidebarCookieCount');
    if (total && loaded) total.textContent=tr(accounts.length+' 个',accounts.length+' accounts');
  }
  function visibleAccounts() {
    const q=filter.q.trim().toLowerCase();
    const cmp={
      id:(a,b)=>a.id-b.id, new:(a,b)=>b.id-a.id, recent:(a,b)=>b.last_ok_at-a.last_ok_at || a.id-b.id,
      fail:(a,b)=>b.fail_count-a.fail_count || a.id-b.id,
    };
    return [...pool.values()].filter(a=>matches(a,filter.tab) &&
      (!filter.route || (filter.route==='busy'?limited(a):String(a.proxy_id)===filter.route)) &&
      (!q || [a.email, a.label, a.note, '#'+a.id, routeTitle(a)].some(v=>v?.toLowerCase().includes(q)))).sort(cmp[filter.sort]);
  }


  function paint(a, row) {
    const id = a.id, [tone, state, hint] = health(a);
    const op = pending.get(id), outcome = results.get(id);
    const via = a.proxy_id ? routes.get(a.proxy_id) : null;
    const last = outcome?.text || (a.last_error?.includes('no SNlM0e')?tr('登录态失效，请更新 Cookie','Sign-in expired'):a.last_error) || (a.rotation==='limited' ? tr('续期限流','Renewal rate limited') : '');
    const secondary = !isOn(a) ? tr('已停用','Disabled') : tone==='good' ? tr('已启用','Enabled') : hint;
    const alias = a.email && a.label && a.email.toLowerCase()!==a.label.toLowerCase() ? a.label : '';
    const note = ['#'+id, a.authuser ? '/u/'+a.authuser : '', alias, a.note].filter(Boolean).join(' · ');
    const duplicate = duplicateEmails.has(a.email);
    row.dataset.duplicate=String(duplicate);
    const toggle = isOn(a) ? 'disable' : 'enable';
    const focus = row.contains(document.activeElement) ? document.activeElement.dataset.action : null;
    row.dataset.id = id;
    row.setAttribute('aria-busy',!!op);
    row.classList.toggle('cp-selected',selected.has(id));
    row.classList.toggle('cp-off',!isOn(a));
    row.innerHTML = `
      <td><input type="checkbox" data-action="select" aria-label="${tr('选择','Select')} #${id}" ${selected.has(id)?'checked':''}></td>
      <td><button data-action="details" class="cp-name" title="${esc(label(a))}">${esc(label(a))}</button>
        <div class="cp-meta">
          ${!a.email?`<button class="cp-identify" data-action="email" title="${title('email')}" ${op?'disabled':''}>${tr('识别邮箱','Identify')}</button>`:''}
          ${duplicate?`<span class="cp-duplicate">${tr('重复邮箱','Duplicate')}</span>`:''}
          <span class="cp-sub" title="${esc(note)}">${esc(note)}</span>
        </div></td>
      <td><span class="cp-status ${!isOn(a)&&tone==='good'?'neutral':tone}">${!isOn(a)&&tone==='good'?tr('已停用','Disabled'):state}</span>
        <div class="cp-sub" title="${esc(a.last_error || hint)}">${!isOn(a)&&tone==='good'?tr('不参与轮转','Excluded'):esc(secondary)}</div></td>
      <td><span class="cp-clip" title="${esc(routeTitle(a))}">${esc(routeTitle(a))}</span>
        <div class="cp-sub ${limited(a)?'warn':''}" title="${via?.retry_at ? tr('最早 ','Earliest ')+date(via.retry_at):''}">${routeState(a)}${via?.retry_at?' · '+clock(via.retry_at).slice(0,5):''}</div></td>
      <td><span title="${date(a.last_ok_at)}">${shortDate(a.last_ok_at)}</span>
        <button data-action="details" class="cp-sub cp-result ${outcome?.kind || (a.last_error?'bad':'')}" title="${esc(outcome?.detail || a.last_error || last)}">${esc(last || tr('查看详情','View details'))}</button></td>
      <td><div class="cp-row-actions">
        <button data-action="check">${title('check')}</button>
        <button data-action="rotate">${title('rotate')}</button>
        <button data-action="${toggle}">${title(toggle)}</button>
        <button data-action="edit" title="${tr('详情与编辑','Details & edit')}" aria-label="${title('edit')} #${id}">${icons.edit}</button>
      </div></td>`;
    if (op) showPending(row,op);
    if (focus) row.querySelector(`[data-action="${focus}"]`)?.focus({preventScroll:true});
  }

  function reconcile(all=false, changedID=null, resetScroll=false) {
    if (!root()) return;
    const tbody=el('tbody'), list=el('.cp-list'), top=list.scrollTop;
    duplicateEmails.clear();
    const seen=new Set();
    for (const a of pool.values()) {
      if (!a.email) continue;
      if (seen.has(a.email)) duplicateEmails.add(a.email);
      seen.add(a.email);
    }
    const accounts=visibleAccounts();
    const ids=new Set(accounts.map(a=>a.id));
    for (const [id,row] of rows) if (!ids.has(id)) { row.remove(); rows.delete(id); }
    for (const id of selected) if (!ids.has(id)) selected.delete(id);
    // 异步完成只更新目标行。即便按最近成功排序，检测完也不把正在看的行移到顶部。
    if (changedID!==null) {
      const order = new Map(visible.map((id,i)=>[id,i]));
      accounts.sort((a,b)=>(order.get(a.id)??Infinity)-(order.get(b.id)??Infinity));
    }
    visible=accounts.map(a=>a.id);
    let before=tbody.firstElementChild;
    for (const a of accounts) {
      let row=rows.get(a.id);
      const fresh=!row;
      if (!row) { row=document.createElement('tr'); rows.set(a.id,row); }
      if (fresh || all || a.id===changedID || row.dataset.duplicate!==String(duplicateEmails.has(a.email))) paint(a,row);
      if (row!==before) tbody.insertBefore(row,before);
      before=row.nextElementSibling;
    }
    el('#cpEmpty').hidden=!!accounts.length;
    el('#cpEmpty').innerHTML = !loaded ? tr('正在读取账号…','Loading accounts…') :
      pool.size ? `${tr('没有符合条件的账号','No matching accounts')} <button class="cp-text" data-action="clear">${tr('清除筛选','Clear filters')}</button>` :
      `${tr('还没有账号','No accounts yet')} <button class="cp-text" data-action="add">${title('add')}</button>`;
    list.scrollTop=resetScroll ? 0 : top;
    header();
    footer();
  }
  function showPending(row,job) {
    row.setAttribute('aria-busy','true');
    for (const b of row.querySelectorAll('.cp-row-actions button, .cp-identify')) b.disabled=true;
    const result=row.querySelector('.cp-result');
    result.className='cp-sub cp-result busy';
    result.title=title(job.action)+(job.queued?tr('排队中',' queued'):tr('中…','…'));
    result.innerHTML='<i class="cp-spin"></i>'+esc(result.title);
  }
  function repaint(id) {
    const row=rows.get(id);
    if (!row || !pool.has(id) || !root()) return;
    if (pending.has(id)) showPending(row,pending.get(id));
    else paint(pool.get(id),row);
  }
  function footer() {
    if (!root()) return;
    const n=selected.size, all=el('#cpAll');
    all.disabled=!visible.length;
    all.checked=n>0 && n===visible.length;
    all.indeterminate=n>0 && n<visible.length;
    const busy=!!batch?.remaining;
    el('#cpCountText').hidden=!!n;
    el('#cpCountText').textContent=tr(`显示 ${visible.length} / ${pool.size} 个账号`,`Showing ${visible.length} of ${pool.size}`);
    el('#cpChosen').hidden=!n;
    el('#cpChosen').textContent=tr(`已选 ${n} 个`,`${n} selected`);
    const missing=visible.filter(id=>!pool.get(id).email && !pending.has(id));
    const fill=el('[data-action=fillEmails]');
    fill.hidden=!!n || !missing.length || busy;
    fill.textContent=tr(`补全邮箱 (${missing.length})`,`Identify missing (${missing.length})`);
    el('[data-action=importMany]').disabled=busy;
    for (const b of root().querySelectorAll('[data-batch]')) {
      b.hidden=!n;
      b.disabled=busy || (b.dataset.batch==='email' && !missing.some(id=>selected.has(id)));
    }
    el('[data-action=unselect]').hidden=!n;
    el('#cpJobs').hidden=!batch && !pending.size;
    const stopButton=el('[data-action=stop]');
    stopButton.hidden=!busy;
    stopButton.disabled=!queue.some(j=>j.batch===batch);
    el('[data-action=dismiss]').hidden=!batch || busy;
    el('[data-action=failures]').hidden=!batch?.failed.size;
    el('#cpCancelled').hidden=!batch?.cancelled;
    if (!batch) {
      el('#cpProgress').textContent=tr(`${pending.size} 项处理中`, `${pending.size} in progress`);
      return;
    }
    const {action,remaining,total,failed,cancelled}=batch;
    const done=total-remaining-cancelled;
    el('#cpProgress').textContent=busy?tr(`批量${title(action)} ${done}/${total}`,`${title(action)} ${done}/${total}`):
      tr(`${title(action)}成功 ${done-failed.size}`, `${title(action)} · ${done-failed.size} succeeded`);
    if (batch.unverified) el('#cpProgress').textContent+=tr(` · 待识别 ${batch.unverified}`,` · ${batch.unverified} pending`);
    el('[data-action=failures]').textContent=action==='add'?tr(`未导入 (${failed.size})`,`Skipped (${failed.size})`):tr(`选中失败项 (${failed.size})`,`Select failed (${failed.size})`);
    el('#cpCancelled').textContent=tr(`已取消 ${cancelled}`,`${cancelled} cancelled`);
  }
  function remove(id) {
    pool.delete(id);
    selected.delete(id);
    results.delete(id);
    versions.set(id,++version);
  }
  function remember(item) {
    pool.set(item.id,item);
    versions.set(item.id,++version);
  }
  function select(ids,on) {
    for (const id of ids) {
      if (on) selected.add(id); else selected.delete(id);
      const row=rows.get(id);
      if (!row) continue;
      row.classList.toggle('cp-selected',on);
      row.querySelector('input').checked=on;
    }
    footer();
  }

  // 批量和单行共用有界队列，同一账号只能有一个操作。切换面板时继续执行。
  function enqueue(id,action,group=null) {
    if (pending.has(id) || !pool.has(id)) return;
    const job={id,action,batch:group,queued:true,session:generation};
    pending.set(id,job);
    if (group) queue.push(job);
    else queue.unshift(job); // 单行操作优先，避免排在整个批次之后。
    if (!group) pump();
    if (job.queued) repaint(id);
  }
  function pump() {
    while (running<3 && queue.length) {
      const job=queue.shift();
      running++;
      job.queued=false;
      repaint(job.id);
      execute(job).finally(()=>{
        if (generation!==job.session) return;
        running--;
        pending.delete(job.id);
        if (job.batch) job.batch.remaining--;
        reconcile(false,job.id);
        pump();
      });
    }
    footer();
  }
  async function execute(job) {
    if (job.action==='add') return importOne(job);
    const {id,action}=job, path='cookies/'+id;
    const status=['enable','disable'].includes(action);
    try {
      const d=action==='delete' ? await request(path,'DELETE') : status ?
        await request(path,'PATCH',{status:action==='enable'?'enabled':'disabled'}) :
        await request(path+'/'+action,'POST');
      if (job.session!==generation) return;
      if (d.item) remember(d.item);
      if (d.ok!==true) throw new Error(t(d.detail || tr('未完成','Not completed')));
      if (action==='rotate' && d.item?.rotation==='rejected') {
        throw new Error(tr('主凭证续期被拒，请检测登录态','Token renewal refused. Check sign-in.'));
      }
      if (action==='delete') {
        remove(id);
        if (root()) { routeOptions(); flash(tr(`已删除账号 #${id}`,`Removed account #${id}`)); }
        return;
      }
      if (!d.item) throw new Error(tr('请同步确认最新状态','Refresh to confirm'));
      const text=status ? (action==='enable'?tr('已启用','Enabled'):tr('已停用','Disabled')) :
        action==='email' ? tr('已识别邮箱','Email identified') :
        action==='check' ? tr('登录有效','Signed in')+` · ${d.took_ms} ms` :
        d.refreshed?.length ? tr('保活成功','Renewed') : tr('无需刷新','No changes');
      const detail=[t(d.detail || ''),d.proxy_name,d.next_sec?tr(`建议 ${d.next_sec} 秒后再保活`,`Next renewal in ${d.next_sec}s`):''].filter(Boolean).join(' · ');
      results.set(id,{text,detail,kind:'good',at:Date.now()/1000});
      if (!job.batch && root() && !visibleAccounts().some(a=>a.id===id)) flash('#'+id+' '+text);
    } catch(e) {
      if (job.session!==generation) return;
      job.batch?.failed.add(id);
      const msg=e.message || tr('连接失败','Connection failed');
      const reason=msg.includes('bound proxy') && msg.includes('unavailable') ?
        tr('绑定出口暂不可用','Bound proxy unavailable') : msg;
      results.set(id,{kind:'bad',text:title(action)+tr('失败 · ',' failed · ')+reason,detail:msg,at:Date.now()/1000});
      if (!job.batch && !rows.has(id) && root()) flash('#'+id+' '+msg);
    }
  }
  // 批量输入与单份 Cookie-Editor 数组明确分开。仅在排队期间持有待提交的凭证。
  function parseImports(text) {
    const raw=text.trim();
    if (!raw) throw new Error(tr('请粘贴待导入账号','Paste accounts first'));
    let items;
    if (raw.startsWith('[')) {
      try { items=JSON.parse(raw); } catch { throw new Error(tr('请检查 JSON 数组格式','Invalid JSON array')); }
    } else {
      items=raw.split(/\r?\n/).map(s=>s.trim()).filter(Boolean);
    }
    if (!items.length) throw new Error(tr('列表为空','Empty list'));
    return items.map((v,i)=>{
      const record=typeof v==='string'?{cookie:v}:v;
      const cookie=record?.cookie;
      const parsed=parseCookieInput(typeof cookie==='string'?cookie:JSON.stringify(cookie));
      const authuser=parseAuthUser(record?.authuser);
      if (!parsed.cookie || !parseCookieStr(parsed.cookie).SAPISID || authuser===null) {
        throw new Error(tr(`第 ${i+1} 项缺少有效 Cookie 或账号序号错误。单个浏览器导出文件请用「导入 Cookie」。`,
          `Entry ${i+1} has an invalid cookie or index. For a single browser export, use Import cookie.`));
      }
      return {cookie:parsed.cookie,authuser,label:String(record.label||''),note:String(record.note||'')};
    });
  }
  async function importMany() {
    if (batch?.remaining) return;
    const session=generation;
    const items=await buildModal({
      title:tr('批量导入账号','Bulk import accounts'),wide:true,
      desc:tr('每行一串 Cookie，或粘贴包含多个账号的 JSON 数组。按邮箱跳过重复项，无法识别的会标为待识别。','One cookie string per line or a JSON array of accounts. Duplicate emails are skipped. Unidentified accounts are marked pending.'),
      bodyHTML:`<textarea rows="8" spellcheck="false" autocomplete="off" aria-label="Cookies" placeholder='[{"cookie":"SAPISID=…; OSID=…","label":"A","authuser":0}]'></textarea>
        <div class="cp-preview"></div>`,
      submitText:tr('开始导入','Start import'),
      onReady:box=>{
        box.classList.add('cp-import');
        const input=box.querySelector('textarea'), preview=box.querySelector('.cp-preview');
        input.oninput=()=>{
          try {
            const list=parseImports(input.value);
            const missing=list.filter(a=>!parseCookieStr(a.cookie).OSID).length;
            preview.textContent=tr(`共 ${list.length} 个账号，${missing} 个缺少 OSID`,`${list.length} accounts, ${missing} missing OSID`);
          } catch(e) {preview.textContent=input.value.trim()?e.message:'';}
        };
      },
      onSubmit:box=>{
        try {return parseImports(box.querySelector('textarea').value);}
        catch(e) {return {error:e.message};}
      },
    });
    if (!items || session!==generation || batch?.remaining) return;
    batch={action:'add',total:items.length,remaining:items.length,failed:new Set(),cancelled:0,issues:[],unverified:0};
    items.forEach((body,i)=>queue.push({id:-(i+1),action:'add',body,batch,session}));
    pump();
  }
  async function importOne(job) {
    const group=job.batch;
    try {
      const d=await request('cookies','POST',job.body);
      if (job.session!==generation) return;
      if (!d.item) throw new Error(tr('请同步确认','Refresh to confirm'));
      remember(d.item);
      if (!d.item.email) group.unverified++;
      if (root()) routeOptions();
    } catch(e) {
      if (job.session!==generation) return;
      group.failed.add(job.id);
      group.issues.push({index:-job.id,message:e.message});
    } finally { delete job.body; }
  }
  function importReport(group) {
    return buildModal({title:tr('未导入的账号','Skipped accounts'),submitText:tr('关闭','Close'),
      bodyHTML:`<ol class="cp-report">${group.issues.slice().sort((a,b)=>a.index-b.index).map(item=>
        `<li value="${item.index}">${esc(item.message)}</li>`).join('')}</ol>`});
  }
  async function bulk(action, targets=selected) {
    if (batch?.remaining) return;
    const eligible=id=>pool.has(id) && !pending.has(id) && !(action==='email' && pool.get(id).email) && !(action==='enable' && isOn(pool.get(id))) &&
      !(action==='disable' && !isOn(pool.get(id)));
    const ids=[...targets].filter(eligible);
    if (!ids.length) return flash(tr('所选账号正在处理或已是目标状态','No selected accounts need this change'));
    if (!await modalConfirm({
      title:tr(`批量${title(action)} ${ids.length} 个账号`,`${title(action)} ${ids.length} accounts`),
      desc:action==='email' ? tr('仅查询缺少邮箱的账号。每个账号读取一次登录页，不发起模型对话，不改变启停或鉴权失败次数。','Only accounts missing an email will be checked. One page request per account, without generating content or changing account health.') :
        tr('仅处理当前选中的适用账号。最多同时执行 3 项，可停止尚未开始的任务。','Only eligible selections will run, up to three at a time. You can stop queued tasks.'),
      confirmText:tr('开始','Start'),
    })) return;
    const jobs=ids.filter(eligible);
    if (!jobs.length || !root()) return;
    batch={action,total:jobs.length,remaining:jobs.length,failed:new Set(),cancelled:0};
    for (const id of jobs) enqueue(id,action,batch);
    pump();
  }
  function stop() {
    queue=queue.filter(job=>{
      if (!batch || job.batch!==batch) return true;
      pending.delete(job.id);
      batch.cancelled++;
      batch.remaining--;
      repaint(job.id);
      return false;
    });
    footer();
  }

  // 使用原生对话框管理焦点；保存时只发送有改动的字段，不覆盖后台新绑定的出口。
  function details(id,edit) {
    const a=pool.get(id);
    if (!a) return;
    const box=document.createElement('dialog');
    box.className='cp-drawer';
    box.setAttribute('aria-labelledby','cpTitle');
    const outcome=results.get(id);
    const options=new Map([[0,tr('自动分配','Automatic')]]);
    for (const p of routes.values()) options.set(p.proxy_id,`#${p.proxy_id} ${p.name}`+(p.state==='disabled'?tr('（已停用）',' (disabled)'):''));
    if (!options.has(a.proxy_id)) options.set(a.proxy_id,routeTitle(a));
    const renewal=({ok:tr('成功','OK'),rejected:tr('续期被拒，请检测登录态','Renewal refused. Check sign-in.'),limited:tr('限流','Limited')})[a.rotation];
    const keyNames=a.key_cookies || [];
    const keyMissing=['OSID','__Secure-1PSID','__Secure-1PSIDTS','SAPISID'].filter(k=>!keyNames.includes(k));
    const facts=[
      [tr('登录邮箱','Login email'),a.email || tr('待识别','Unknown')],
      [tr('最近成功','Last success'),date(a.last_ok_at)], [tr('最近使用','Last used'),date(a.last_used_at)],
      [tr('凭证续期','Token renewal'),renewal ? shortDate(a.rotation_at)+' · '+renewal : tr('暂无记录','No record')],
      [tr('绑定出口','Proxy'),routeTitle(a)+' · '+routeState(a)],
      [tr('关键项','Key cookies'),`${keyNames.length}/10 · SAPISID ${a.sapisid_tail?'…'+a.sapisid_tail:'—'}`],
      [tr('鉴权失败','Auth failures'),a.fail_count],
    ];
    const message=outcome ? [date(outcome.at),outcome.text,outcome.detail && !outcome.text.includes(outcome.detail)?outcome.detail:''].filter(Boolean).join(' · ') : '';
    box.innerHTML=`<form>
      <header><div><span>COOKIE #${id}</span><h2 id="cpTitle">${esc(label(a))}</h2></div>
        <button type="button" class="cp-btn" data-dismiss aria-label="${tr('关闭','Close')}">${icons.close}</button></header>
      <div class="cp-body">
        ${message?`<div class="cp-info ${outcome.kind}">${esc(message)}</div>`:''}
        ${a.last_error?`<div class="cp-info bad">${esc(a.last_error)}</div>`:''}
        ${duplicateEmails.has(a.email)?`<div class="cp-info warn">${tr('同邮箱账号','Same email')} ${[...pool.values()].filter(b=>b.id!==id && b.email===a.email).map(b=>'#'+b.id).join(', ')}</div>`:''}
        <dl>${facts.map(([k,v])=>`<dt>${k}</dt><dd>${esc(v)}</dd>`).join('')}</dl>
        ${keyMissing.length?`<div class="cp-info warn">${tr('缺少','Missing')} ${esc(keyMissing.join(', '))}</div>`:''}
        <details><summary>${tr('查看已保存的关键项名称','Show stored key names')}</summary><small>${esc(keyNames.join(' · ') || '—')}</small></details>
        <div class="cp-line"><h3>${tr('账号设置','Account settings')}</h3>
        <button type="button" data-replace class="cp-text">${title('replace')}</button></div>
        <div class="cp-fields"><label>${tr('标签','Label')}<input name="label" type="text" value="${esc(a.label)}"></label>
        <label>${tr('账号序号','Index')}<input name="authuser" type="number" min="0" max="9" required value="${a.authuser || 0}"></label></div>
        <label>${tr('备注','Note')}<textarea name="note" rows="2" placeholder="${tr('按用途、分组等标记，方便搜索','Searchable tags or notes')}">${esc(a.note)}</textarea></label>
        <label>${tr('绑定出口','Bound proxy')}<select name="proxy_id">${[...options].map(([k,v])=>`<option value="${k}" ${k===a.proxy_id?'selected':''}>${esc(v)}</option>`).join('')}</select></label>
        <div class="cp-info bad" role="alert" hidden></div>
      </div>
      <footer><button data-remove type="button" class="cp-text bad">${tr('删除账号','Delete account')}</button>
        <button data-dismiss type="button" class="cp-btn">${tr('取消','Cancel')}</button>
        <button type="submit" class="cp-btn cp-main">${tr('保存更改','Save changes')}</button></footer>
    </form>`;
    document.body.append(box);
    const form=box.querySelector('form');
    const lock=on=>{
      for (const control of form.elements) if (!control.hasAttribute('data-dismiss')) control.disabled=on;
    };
    lock(pending.has(id));
    box.onclose=()=>box.remove();
    box.querySelectorAll('[data-dismiss]').forEach(b=>b.onclick=()=>box.close());
    box.onclick=e=>{ if (e.target===box && !pending.has(id)) box.close(); };
    box.querySelector('[data-replace]').onclick=()=>{ box.close(); addCookieAcct(a); };
    box.querySelector('[data-remove]').onclick=async()=>{
      box.close();
      if (await modalConfirm({title:tr('删除账号','Delete account'),danger:true,confirmText:title('delete'),
        desc:esc(tr(`确定删除 #${id} ${label(a)}？此操作无法撤销。`,`Permanently delete #${id} ${label(a)}?`))})) enqueue(id,'delete');
    };
    form.onsubmit=async e=>{
      e.preventDefault();
      if (pending.has(id)) return;
      const body={};
      for (const [key,raw] of new FormData(form)) {
        const value=['proxy_id','authuser'].includes(key)?Number(raw):raw.trim();
        if (value!==a[key]) body[key]=value;
      }
      if (!Object.keys(body).length) return box.close();
      lock(true);
      const submit=form.querySelector('[type=submit]');
      submit.textContent=tr('保存中…','Saving…');
      try {
        await save(id,body,'edit');
        box.close();
      } catch(e) {
        lock(false);
        submit.textContent=tr('保存更改','Save changes');
        const msg=box.querySelector('[role=alert]');
        msg.hidden=false;
        msg.textContent=e.message;
        msg.scrollIntoView({block:'nearest'});
      }
    };
    box.showModal();
    if (edit && !pending.has(id) && window.innerWidth>720) form.elements.label.focus();
  }

  async function save(id,body,action) {
    if (pending.has(id)) throw new Error(tr('账号正在处理中','Action in progress'));
    const session=generation;
    pending.set(id,{action});
    repaint(id);
    footer();
    try {
      const result=await request(id?'cookies/'+id:'cookies',id?'PATCH':'POST',body);
      if (session!==generation) return;
      if (!result.item) throw new Error(tr('请同步确认最新状态','Refresh to confirm'));
      const a=result.item;
      remember(a);
      const text=action==='edit'?tr('已保存','Saved'):!a.email?tr('已保存 · 邮箱待识别','Saved · Email pending'):id?tr('凭证已更新','Cookie replaced'):tr('已导入','Imported');
      results.set(a.id,{kind:'good',text,at:Date.now()/1000});
      if (root()) {
        routeOptions();
        reconcile(false,id || null);
        flash('#'+a.id+' '+text);
      }
    } finally {
      if (session===generation) {
        pending.delete(id);
        repaint(id);
        footer();
      }
    }
  }
  function applyFilter() {
    el('#cpQuery').value=filter.q;
    el('#cpRoute').value=filter.route;
    el('#cpSort').value=filter.sort;
    reconcile(false,null,true);
  }
  function clearFilter() {
    Object.assign(filter,{tab:'all',route:'',q:''});
    applyFilter();
  }
  function mount() {
    rows.clear();
    routeOptions();
    const active=document.querySelector('nav button[data-page=cookies]');
    if (active && window.innerWidth<=900) active.scrollIntoView({inline:'center',block:'nearest'});
    applyFilter();
    el('.cp-list').scrollTop=savedTop;
    el('#cpQuery').oninput=e=>{filter.q=e.target.value;reconcile(false,null,true);};
    el('#cpRoute').onchange=e=>{filter.route=e.target.value;applyFilter();};
    el('#cpSort').onchange=e=>{filter.sort=e.target.value;applyFilter();};
    el('#cpAll').onchange=e=>select(visible,e.target.checked);
    root().onclick=e=>{
      const button=e.target.closest('button,input[data-action]');
      if (!button || button.disabled) return;
      if (button.dataset.tab) { filter.tab=button.dataset.tab; applyFilter(); return; }
      if (button.dataset.batch) return bulk(button.dataset.batch);
      const id=Number(button.closest('tr')?.dataset.id), action=button.dataset.action;
      switch (action) {
        case 'sync': return sync();
        case 'clear': return clearFilter();
        case 'unselect': return select([...selected],false);
        case 'select': return select([id],button.checked);
        case 'fillEmails': return bulk('email',visible);
        case 'importMany': return importMany();
        case 'add': return addCookieAcct();
        case 'details': case 'edit': return details(id,action==='edit');
        case 'stop': return stop();
        case 'dismiss': batch=null; return footer();
        case 'failures':
          if (!batch) return;
          if (batch.action==='add') return importReport(batch);
          clearFilter();
          select([...selected],false);
          select([...batch.failed].filter(i=>pool.has(i)),true);
          rows.get([...selected][0])?.scrollIntoView({block:'center'});
          return;
        case 'email': case 'check': case 'rotate': case 'enable': case 'disable': return enqueue(id,action);
      }
    };
    sync();
  }
  function leave() {
    if (root()) savedTop=el('.cp-list').scrollTop;
    rows.clear();
  }
  function reset() {
    generation++; syncID++; duplicateEmails.clear();
    for (const m of [pool,routes,rows,selected,pending,results,versions]) m.clear();
    queue=[]; visible=[]; batch=null; loaded=syncing=false; syncTime=savedTop=running=0; syncError='';
    Object.assign(filter,{tab:'all',route:'',sort:'id',q:''});
    document.querySelector('.cp-drawer')?.close();
  }
  return {view,mount,leave,reset,save};
})();
