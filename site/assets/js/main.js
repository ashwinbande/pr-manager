(function(){
"use strict";
var live=document.getElementById('live');
function announce(msg){ if(live){ live.textContent=''; setTimeout(function(){live.textContent=msg;},30);} }

/* Theme toggle */
var themeBtn=document.getElementById('themeBtn');
function currentTheme(){ return document.documentElement.dataset.theme || (window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark'); }
function syncThemeBtn(){ var t=currentTheme(); var light=t==='light';
  themeBtn.textContent=light?'☾ Dark':'☀ Light';
  themeBtn.setAttribute('aria-pressed', String(light));
  themeBtn.setAttribute('aria-label', light?'Switch to dark theme':'Switch to light theme'); }
themeBtn.addEventListener('click',function(){ var next=currentTheme()==='light'?'dark':'light';
  document.documentElement.dataset.theme=next; try{localStorage.setItem('prm-theme',next);}catch(e){} syncThemeBtn(); announce(next+' theme on'); });
syncThemeBtn();

/* Tabs (role=tablist, arrow keys) */
document.querySelectorAll('[data-tabs]').forEach(function(group){
  var tabs=[].slice.call(group.querySelectorAll('[role="tab"]'));
  function select(tab,focus){
    tabs.forEach(function(t){ var on=t===tab; t.setAttribute('aria-selected',String(on)); t.tabIndex=on?0:-1;
      var p=document.getElementById(t.getAttribute('aria-controls')); if(p) p.hidden=!on; });
    if(focus) tab.focus();
  }
  tabs.forEach(function(tab,i){
    tab.addEventListener('click',function(){select(tab,false);});
    tab.addEventListener('keydown',function(e){
      var j=null;
      if(e.key==='ArrowRight') j=(i+1)%tabs.length;
      if(e.key==='ArrowLeft') j=(i-1+tabs.length)%tabs.length;
      if(e.key==='Home') j=0; if(e.key==='End') j=tabs.length-1;
      if(j!==null){ e.preventDefault(); select(tabs[j],true); }
    });
  });
});

/* Copy buttons on every <pre> */
document.querySelectorAll('pre').forEach(function(pre){
  if(pre.querySelector('.copy-btn') || !pre.querySelector('code')) return;
  var ctx='code block'; var prev=pre.previousElementSibling;
  while(prev && !/H[1234]/.test(prev.tagName)) prev=prev.previousElementSibling;
  var first=(pre.querySelector('code').innerText||'').trim().split('\n')[0].slice(0,60);
  if(prev && prev.innerText.trim()) ctx=prev.innerText.trim().slice(0,60);
  else if(first) ctx=first;
  var b=document.createElement('button'); b.type='button'; b.className='btn copy-btn'; b.textContent='Copy';
  b.setAttribute('aria-label','Copy: '+ctx);
  b.addEventListener('click',function(){
    var text=pre.querySelector('code').innerText.trim();
    function ok(){ b.textContent='Copied ✓'; announce('Copied to clipboard'); setTimeout(function(){b.textContent='Copy';},1800); }
    function fail(){ b.textContent='Copy failed — select text'; announce('Copy failed; select the text manually'); setTimeout(function(){b.textContent='Copy';},2200); }
    function fallback(){ var r=document.createRange(); r.selectNodeContents(pre.querySelector('code'));
      var s=window.getSelection(); s.removeAllRanges(); s.addRange(r);
      var done=false; try{done=document.execCommand('copy');}catch(e){}
      s.removeAllRanges(); done?ok():fail(); }
    if(navigator.clipboard && navigator.clipboard.writeText){ navigator.clipboard.writeText(text).then(ok,fallback); }
    else fallback();
  });
  pre.appendChild(b);
});

/* Cheat-sheet search */
var cmdSearch=document.getElementById('cmdSearch');
if(cmdSearch){
  var rows=[].slice.call(document.querySelectorAll('#cmdTable tbody tr'));
  var count=document.getElementById('cmdCount');
  function filterCmd(){
    var q=cmdSearch.value.trim().toLowerCase(), n=0;
    rows.forEach(function(r){ var hay=(r.textContent+' '+(r.dataset.search||'')).toLowerCase();
      var show=!q || hay.indexOf(q)>-1; r.style.display=show?'':'none'; if(show)n++; });
    count.textContent=n+' of '+rows.length+' command groups shown';
  }
  cmdSearch.addEventListener('input',filterCmd); filterCmd();
  document.addEventListener('keydown',function(e){
    if(e.key==='/' && !/INPUT|TEXTAREA|SELECT/.test(document.activeElement.tagName) && !document.activeElement.isContentEditable){ e.preventDefault(); cmdSearch.focus(); }
    if(e.key==='Escape' && document.activeElement===cmdSearch){ cmdSearch.value=''; filterCmd(); cmdSearch.blur(); }
  });
}

/* Event catalog filter */
var chips=[].slice.call(document.querySelectorAll('.chip[data-filter]'));
var erows=[].slice.call(document.querySelectorAll('#eventTable tbody tr'));
var ecount=document.getElementById('eventCount');
function filterEvents(f){
  var bindable=0,total=0; erows.forEach(function(r){ var show=f==='all'||r.dataset.kind===f||(f==='schedule'&&r.dataset.kind==='schedule');
    r.style.display=show?'':'none';
    if(show){ var c=r.querySelectorAll('td:first-child code').length; total+=c; if(r.dataset.kind!=='schedule') bindable+=c; } });
  if(ecount) ecount.textContent=bindable+' bindable events shown'+(total>bindable?' + '+(total-bindable)+' pseudo-event':'')+' ('+total+' named)';
}
chips.forEach(function(c){ c.addEventListener('click',function(){
  chips.forEach(function(x){ var on=x===c; x.classList.toggle('active',on); x.setAttribute('aria-pressed',String(on)); });
  filterEvents(c.dataset.filter);
});});
filterEvents('all');

/* TUI key demo */
var pane=document.querySelector('.detail-pane');
document.querySelectorAll('.keychips button').forEach(function(btn){
  btn.addEventListener('click',function(){
    document.querySelectorAll('.keychips button').forEach(function(x){x.classList.remove('active'); x.setAttribute('aria-pressed','false');});
    btn.classList.add('active'); btn.setAttribute('aria-pressed','true');
    if(pane){ pane.querySelector('.detail-key').innerHTML='<kbd>'+btn.dataset.key+'</kbd>';
      pane.querySelector('.detail-text').textContent=btn.dataset.detail; }
  });
});

/* Hook builder */
var hookEvent=document.getElementById('hookEvent'), hookKind=document.getElementById('hookKind');
if(hookEvent && hookKind){
  function Y(ev,line){return '# tracking.yaml \u2014 on this PR\'s entry:\nhooks:\n  '+ev+':\n    - '+line;}
  function C(cmd,body){return 'pr-manager pr add-hook owner/my-app#7002 '+cmd+' --'+body;}
  var HOOKS={
    review_approved:{desc:'Fires when an effective approval lands \u2014 the classic \u201cstop context-switching\u201d moment.',
      notify:{yaml:Y('review_approved','notify: {body: "#{{pr_number}} approved in {{feature}}"}'), cli:C('review_approved','notify-body "#{{pr_number}} approved in {{feature}}"')},
      command:{yaml:Y('review_approved','command: "terminal-notifier -title \\"#$PR_MANAGER_PR_NUMBER approved\\" -open $PR_MANAGER_PR_URL"'), cli:C('review_approved','command "terminal-notifier -title \\"#$PR_MANAGER_PR_NUMBER approved\\" -open $PR_MANAGER_PR_URL"')}},
    ci_failed:{desc:'Fires when CI turns red. Ping the team channel instead of refreshing the PR page.',
      notify:{yaml:Y('ci_failed','notify: {body: "CI red: {{pr_url}}"}'), cli:C('ci_failed','notify-body "CI red: {{pr_url}}"')},
      command:{yaml:Y('ci_failed','command: "orca slack post \'#team\' --message \\"CI red: $PR_MANAGER_PR_URL\\""'), cli:C('ci_failed','command "orca slack post \'#team\' --message \\"CI red: $PR_MANAGER_PR_URL\\""')}},
    reminder_due:{desc:'Fires when a review has waited past your timeout (default 48h, repeats 24h). The polite nudge, automated.',
      notify:{yaml:Y('reminder_due','notify: {body: "Waiting {{waiting}}h: {{pr_url}}"}'), cli:C('reminder_due','notify-body "Waiting {{waiting}}h: {{pr_url}}"')},
      command:{yaml:Y('reminder_due','command: "orca slack post \'#team\' --message \\"Friendly ping: $PR_MANAGER_PR_URL waiting $PR_MANAGER_WAITING_HOURS h\\""'), cli:C('reminder_due','command "orca slack post \'#team\' --message \\"Friendly ping: $PR_MANAGER_PR_URL waiting $PR_MANAGER_WAITING_HOURS h\\""')}},
    stack_unblocked:{desc:'Fires when the lower PR in your stack clears. Time to rebase / self-review the next one.',
      notify:{yaml:Y('stack_unblocked','notify: {body: "Unblocked in {{feature}}: {{pr_url}}"}'), cli:C('stack_unblocked','notify-body "Unblocked in {{feature}}: {{pr_url}}"')},
      command:{yaml:Y('stack_unblocked','command: "echo \'stack clear: $PR_MANAGER_PR_URL\' >> ~/stack-log.txt"'), cli:C('stack_unblocked','command "echo \'stack clear: $PR_MANAGER_PR_URL\' >> ~/stack-log.txt"')}},
    ready_to_merge:{desc:'Fires when approved + CI green + no conflict + zero unresolved threads + not stack-blocked. Merge-ready, zero refreshing.',
      notify:{yaml:Y('ready_to_merge','notify: {title: "Ready to merge", body: "#{{pr_number}} is clear to merge"}'), cli:'pr-manager pr add-hook owner/my-app#7002 ready_to_merge \\\n  --notify-title "Ready to merge" --notify-body "#{{pr_number}} is clear to merge"'},
      command:{yaml:Y('ready_to_merge','command: "echo \'ready: $PR_MANAGER_PR_URL\' | tee -a ~/merge-queue.txt"'), cli:C('ready_to_merge','command "echo \'ready: $PR_MANAGER_PR_URL\' | tee -a ~/merge-queue.txt"')}},
    pr_merged:{desc:'Fires on merge. Great for cleanup scripts, changelog notes, or \u201cnext PR please\u201d pings.',
      notify:{yaml:Y('pr_merged','notify: {body: "#{{pr_number}} merged"}'), cli:C('pr_merged','notify-body "#{{pr_number}} merged"')},
      command:{yaml:Y('pr_merged','command: "echo merged $PR_MANAGER_PR_URL >> ~/merged.log"'), cli:C('pr_merged','command "echo merged $PR_MANAGER_PR_URL >> ~/merged.log"')}},
  };
  var yEl=document.getElementById('hookYaml'), cEl=document.getElementById('hookCli'), tEl=document.getElementById('hookTest'), dEl=document.getElementById('hookDesc');
  function renderHook(){
    var ev=hookEvent.value, kind=hookKind.value, h=HOOKS[ev][kind];
    dEl.textContent=HOOKS[ev].desc;
    yEl.textContent=h.yaml; cEl.textContent=h.cli;
    tEl.textContent='pr-manager hooks test '+ev+' --pr owner/my-app#7002\n# dry-run: renders, does not run. Add --execute only when you mean it.';
  }
  hookEvent.addEventListener('change',renderHook); hookKind.addEventListener('change',renderHook); renderHook();
}

/* Command palette (Cmd/Ctrl+K) */
var dialog=document.getElementById('palette'), pInput=document.getElementById('paletteInput'), pList=document.getElementById('paletteList');
var targets=[
  ['★ Hooks — build a hook (command / notify)','#hooks-live'],['★ Agents — agent-first tour','#agents-live'],
  ['Install — build, script, completion','#install'],['Quick start — 5 minutes','#quickstart'],
  ['Config files — two you edit, two you must not','#files'],['TUI key map (interactive)','#tui'],
  ['CLI scenarios — track a stack','#cli'],['CLI cheat-sheet (searchable)','#cli'],
  ['Hooks & events catalog','#hooks'],['Schedules (cron)','#hooks'],
  ['Daemon — install, poll, status','#daemon'],['Merged PRs: keep or remove','#daemon'],
  ['Agents — agent setup, commands, skills','#agents'],['Budgets & honest limits','#budgets'],
  ['FAQ','#faq'],['GitHub repository','https://github.com/ashwinbande/pr-manager']
];
function renderPalette(q){
  pList.innerHTML=''; var hits=targets.filter(function(t){return !q||t[0].toLowerCase().indexOf(q)>-1;});
  hits.forEach(function(t,i){ var li=document.createElement('li');
    var a=document.createElement('a'); a.href=t[1]; a.textContent=t[0]; if(i===0)a.classList.add('active');
    a.addEventListener('click',function(e){ dialog.close();
      var href=a.getAttribute('href');
      if(href && href.charAt(0)==='#'){ var t=document.querySelector(href); if(t){ if(!t.hasAttribute('tabindex')) t.setAttribute('tabindex','-1'); setTimeout(function(){t.focus({preventScroll:true});},0); } } });
    li.appendChild(a); pList.appendChild(li); });
  if(!hits.length){ var li=document.createElement('li'); li.textContent='No matches — try “hooks” or “merge”.'; pList.appendChild(li); }
}
function openPalette(){ renderPalette(''); pInput.value=''; if(dialog.showModal) dialog.showModal(); pInput.focus(); }
document.getElementById('paletteBtn').addEventListener('click',openPalette);
document.addEventListener('keydown',function(e){
  if((e.metaKey||e.ctrlKey) && e.key.toLowerCase()==='k'){ e.preventDefault(); dialog.open?dialog.close():openPalette(); }
  if(dialog.open && (e.key==='ArrowDown'||e.key==='ArrowUp')){
    var items=[].slice.call(pList.querySelectorAll('a')); if(!items.length)return;
    var idx=items.indexOf(document.activeElement);
    idx = idx===-1 ? (e.key==='ArrowDown'?0:items.length-1)
      : (e.key==='ArrowDown' ? Math.min(idx+1,items.length-1) : Math.max(idx-1,0));
    items.forEach(function(a,i){a.classList.toggle('active',i===idx);});
    items[idx].focus(); e.preventDefault();
  }
});
pInput.addEventListener('input',function(){renderPalette(pInput.value.trim().toLowerCase());});
document.querySelectorAll('.tablewrap').forEach(function(w,i){ w.setAttribute('tabindex','0'); w.setAttribute('role','region'); w.setAttribute('aria-label','Scrollable table '+(i+1)); });
})();
