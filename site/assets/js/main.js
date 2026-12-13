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
  var b=document.createElement('button'); b.type='button'; b.className='btn copy-btn'; b.textContent='Copy';
  b.setAttribute('aria-label','Copy code block');
  b.addEventListener('click',function(){
    var text=pre.querySelector('code').innerText.trim();
    function done(){ b.textContent='Copied ✓'; announce('Copied to clipboard'); setTimeout(function(){b.textContent='Copy';},1800); }
    if(navigator.clipboard && navigator.clipboard.writeText){ navigator.clipboard.writeText(text).then(done,function(){fallback();}); }
    else fallback();
    function fallback(){ var r=document.createRange(); r.selectNodeContents(pre.querySelector('code'));
      var s=window.getSelection(); s.removeAllRanges(); s.addRange(r); try{document.execCommand('copy');}catch(e){} done(); }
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
    if(e.key==='/' && !/INPUT|TEXTAREA/.test(document.activeElement.tagName)){ e.preventDefault(); cmdSearch.focus(); }
    if(e.key==='Escape' && document.activeElement===cmdSearch){ cmdSearch.value=''; filterCmd(); cmdSearch.blur(); }
  });
}

/* Event catalog filter */
var chips=[].slice.call(document.querySelectorAll('.chip[data-filter]'));
var erows=[].slice.call(document.querySelectorAll('#eventTable tbody tr'));
var ecount=document.getElementById('eventCount');
function filterEvents(f){
  var n=0; erows.forEach(function(r){ var show=f==='all'||r.dataset.kind===f||(f==='schedule'&&r.dataset.kind==='schedule');
    r.style.display=show?'':'none'; if(show)n++; });
  if(ecount) ecount.textContent=n+' events shown';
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
    document.querySelectorAll('.keychips button').forEach(function(x){x.classList.remove('active');});
    btn.classList.add('active');
    if(pane){ pane.querySelector('.detail-key').innerHTML='<kbd>'+btn.dataset.key+'</kbd>';
      pane.querySelector('.detail-text').textContent=btn.dataset.detail; }
  });
});

/* Hook builder */
var hookEvent=document.getElementById('hookEvent'), hookKind=document.getElementById('hookKind');
if(hookEvent && hookKind){
  var HOOKS={
    review_approved:{desc:'Fires when an effective approval lands. Classic “stop context-switching, your PR is approved” moment.',
      notify:{yaml:'hooks:\n  review_approved:\n    - notify: {body: "#{{pr_number}} approved in {{feature_name}}"}',
              cli:'pr-manager feature add-hook "Entity resolution" review_approved \\\n  --notify-body "#{{pr_number}} approved in {{feature_name}}"'},
      command:{yaml:'hooks:\n  review_approved:\n    - command: "terminal-notifier -title \\"#$PR_MANAGER_PR_NUMBER approved\\" -open $PR_MANAGER_PR_URL"',
               cli:'pr-manager pr add-hook owner/my-app#7002 review_approved \\\n  --command "terminal-notifier -title \\"#$PR_MANAGER_PR_NUMBER approved\\" -open $PR_MANAGER_PR_URL"'}},
    ci_failed:{desc:'Fires when CI turns red. Ping the team channel instead of refreshing the PR page.',
      notify:{yaml:'hooks:\n  ci_failed:\n    - notify: {body: "CI red: {{pr_url}}"}',
              cli:'pr-manager pr add-hook owner/my-app#7002 ci_failed --notify-body "CI red: {{pr_url}}"'},
      command:{yaml:'hooks:\n  ci_failed:\n    - command: "orca slack post \'#team\' --message \\"CI red: $PR_MANAGER_PR_URL\\""',
               cli:'pr-manager pr add-hook owner/my-app#7002 ci_failed \\\n  --command "orca slack post \'#team\' --message \\"CI red: $PR_MANAGER_PR_URL\\""'}},
    reminder_due:{desc:'Fires when a review has waited past your timeout (default 48h, repeats 24h). The polite nudge, automated.',
      notify:{yaml:'hooks:\n  reminder_due:\n    - notify: {body: "Waiting {{waiting_hours}}h: {{pr_url}}"}',
              cli:'pr-manager pr add-hook owner/my-app#7002 reminder_due --notify-body "Waiting on review: {{pr_url}}"'},
      command:{yaml:'hooks:\n  reminder_due:\n    - command: "orca slack post \'#team\' --message \\"Friendly ping: $PR_MANAGER_PR_URL waiting $PR_MANAGER_WAITING_HOURS h\\""',
               cli:'pr-manager pr add-hook owner/my-app#7002 reminder_due \\\n  --command "orca slack post \'#team\' --message \\"Friendly ping: $PR_MANAGER_PR_URL\\""'}},
    stack_unblocked:{desc:'Fires when the lower PR in your stack clears. Time to rebase / self-review the next one.',
      notify:{yaml:'hooks:\n  stack_unblocked:\n    - notify: {body: "{{feature_name}}: next PR unblocked — {{pr_url}}"}',
              cli:'pr-manager pr add-hook owner/my-app#7004 stack_unblocked --notify-body "Unblocked: {{pr_url}}"'},
      command:{yaml:'hooks:\n  stack_unblocked:\n    - command: "echo \'stack clear: $PR_MANAGER_PR_URL\' >> ~/stack-log.txt"',
               cli:'pr-manager pr add-hook owner/my-app#7004 stack_unblocked --command "echo unblocked $PR_MANAGER_PR_URL"'}},
    ready_to_merge:{desc:'Fires when approved + CI green + no conflict + zero unresolved threads + not stack-blocked. Merge-ready, zero refreshing.',
      notify:{yaml:'hooks:\n  ready_to_merge:\n    - notify: {title: "Ready to merge", body: "#{{pr_number}} is clear to merge"}',
              cli:'pr-manager pr add-hook owner/my-app#7002 ready_to_merge \\\n  --notify-title "Ready to merge" --notify-body "#{{pr_number}} is clear to merge"'},
      command:{yaml:'hooks:\n  ready_to_merge:\n    - command: "echo \'ready: $PR_MANAGER_PR_URL\' | tee -a ~/merge-queue.txt"',
               cli:'pr-manager pr add-hook owner/my-app#7002 ready_to_merge --command "echo ready $PR_MANAGER_PR_URL"'}},
    pr_merged:{desc:'Fires on merge. Great for cleanup scripts, changelog notes, or “next PR please” pings.',
      notify:{yaml:'hooks:\n  pr_merged:\n    - notify: {body: "#{{pr_number}} merged 🎉"}',
              cli:'pr-manager pr add-hook owner/my-app#7002 pr_merged --notify-body "#{{pr_number}} merged"'},
      command:{yaml:'hooks:\n  pr_merged:\n    - command: "echo \'merged $PR_MANAGER_PR_URL at $(date)\' >> ~/merged.log"',
               cli:'pr-manager pr add-hook owner/my-app#7002 pr_merged --command "echo merged $PR_MANAGER_PR_URL"'}},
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
  ['Config files — the four YAML files','#quickstart'],['TUI key map (interactive)','#tui'],
  ['CLI scenarios — track a stack','#cli'],['CLI cheat-sheet (searchable)','#cli'],
  ['Hooks & events catalog','#hooks'],['Schedules (cron)','#hooks'],
  ['Daemon — install, poll, status','#daemon'],['Merged PRs: keep or remove','#daemon'],
  ['Agents — agent setup, commands, skills','#agents'],['Budgets & honest limits','#daemon'],
  ['FAQ','#faq'],['GitHub repository','https://github.com/ashwinbande/pr-manager']
];
function renderPalette(q){
  pList.innerHTML=''; var hits=targets.filter(function(t){return !q||t[0].toLowerCase().indexOf(q)>-1;});
  hits.forEach(function(t,i){ var li=document.createElement('li');
    var a=document.createElement('a'); a.href=t[1]; a.textContent=t[0]; if(i===0)a.classList.add('active');
    a.addEventListener('click',function(){ dialog.close(); });
    li.appendChild(a); pList.appendChild(li); });
  if(!hits.length){ var li=document.createElement('li'); li.textContent='No matches — try “hooks” or “merge”.'; pList.appendChild(li); }
}
function openPalette(){ renderPalette(''); pInput.value=''; if(dialog.showModal) dialog.showModal(); pInput.focus(); }
document.getElementById('paletteBtn').addEventListener('click',openPalette);
document.addEventListener('keydown',function(e){
  if((e.metaKey||e.ctrlKey) && e.key.toLowerCase()==='k'){ e.preventDefault(); dialog.open?dialog.close():openPalette(); }
  if(dialog.open && (e.key==='ArrowDown'||e.key==='ArrowUp')){
    var items=[].slice.call(pList.querySelectorAll('a')); if(!items.length)return;
    var idx=items.findIndex(function(a){return a.classList.contains('active');});
    idx=e.key==='ArrowDown'?(idx+1)%items.length:(idx-1+items.length)%items.length;
    items.forEach(function(a,i){a.classList.toggle('active',i===idx);}); e.preventDefault();
  }
  if(dialog.open && e.key==='Enter'){
    var act=pList.querySelector('a.active'); if(act && document.activeElement===pInput){ e.preventDefault(); dialog.close(); location.hash=act.getAttribute('href'); }
  }
});
pInput.addEventListener('input',function(){renderPalette(pInput.value.trim().toLowerCase());});
})();
