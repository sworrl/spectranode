(function(){
  var store={get:function(k){try{return JSON.parse(localStorage.getItem(k))}catch(e){return null}},
             set:function(k,v){try{localStorage.setItem(k,JSON.stringify(v))}catch(e){}}};

  // ---- copy buttons
  document.querySelectorAll('.code').forEach(function(box){
    var b=document.createElement('button');b.type='button';b.className='copy';b.textContent='Copy';
    b.addEventListener('click',function(){
      var pre=box.querySelector('pre'),text=pre.innerText;
      var done=function(){b.textContent='Copied';setTimeout(function(){b.textContent='Copy'},1400)};
      var fallback=function(){var r=document.createRange();r.selectNodeContents(pre);var s=getSelection();s.removeAllRanges();s.addRange(r);b.textContent='Selected'};
      try{navigator.clipboard.writeText(text).then(done,fallback)}catch(e){fallback()}
    });
    box.appendChild(b);
  });

  // ---- BOM
  var bom=store.get('sn-bom')||{tiers:{iss:true,hf:true,tx:false},have:{},rig:'ic7300'};
  var rows=[].slice.call(document.querySelectorAll('#bomtable tbody tr'));
  var tierBoxes=[].slice.call(document.querySelectorAll('.tier input[data-tier]'));
  var money=function(n){return '$'+n.toLocaleString('en-US')};
  tierBoxes.forEach(function(cb){
    if(bom.tiers[cb.dataset.tier]!=null)cb.checked=bom.tiers[cb.dataset.tier];
    cb.addEventListener('change',function(){bom.tiers[cb.dataset.tier]=cb.checked;renderBom()});
  });
  rows.forEach(function(tr){
    var cb=tr.querySelector('td.have input');if(!cb)return;
    cb.checked=!!bom.have[tr.dataset.id];
    cb.addEventListener('change',function(){bom.have[tr.dataset.id]=cb.checked;renderBom()});
  });
  document.querySelectorAll('input[name="rig"]').forEach(function(r){
    r.checked=r.value===bom.rig;
    r.addEventListener('change',function(){if(r.checked){bom.rig=r.value;renderBom()}});
  });
  function renderBom(){
    var buy=0,all=0,items=0;
    rows.forEach(function(tr){
      var t=tr.dataset.tier,on=t==='core'||!!bom.tiers[t];
      tr.hidden=!on;
      if(!on||tr.classList.contains('grp'))return;
      var dim=(tr.dataset.pick&&tr.dataset.id!==bom.rig)||(tr.dataset.only&&tr.dataset.only!==bom.rig);
      tr.style.opacity=dim?'.45':'';
      var have=!!bom.have[tr.dataset.id];
      tr.classList.toggle('owned',have);
      if(dim)return;
      var p=+tr.dataset.price||0;
      all+=p;
      if(!have&&!tr.dataset.optional){buy+=p;items++}
    });
    document.getElementById('sum-buy').textContent=money(buy);
    document.getElementById('sum-all').textContent=money(all);
    document.getElementById('sum-items').textContent=items;
    store.set('sn-bom',bom);
  }
  renderBom();

  // ---- checklist
  var checks=store.get('sn-checks')||{};
  var boxes=[].slice.call(document.querySelectorAll('#checks input[type=checkbox]'));
  function renderChecks(){
    var n=boxes.filter(function(b){return b.checked}).length;
    document.getElementById('chk-count').textContent=n+' of '+boxes.length+' passed';
    document.getElementById('chk-bar').style.width=(100*n/boxes.length)+'%';
  }
  boxes.forEach(function(b){
    b.checked=!!checks[b.id];
    b.addEventListener('change',function(){checks[b.id]=b.checked;store.set('sn-checks',checks);renderChecks()});
  });
  var reset=document.getElementById('chk-reset'),armed=false,timer;
  reset.addEventListener('click',function(){
    if(!armed){armed=true;reset.textContent='Click again to clear';reset.classList.add('armed');
      timer=setTimeout(function(){armed=false;reset.textContent='Clear ticks';reset.classList.remove('armed')},3000);return}
    clearTimeout(timer);armed=false;reset.textContent='Clear ticks';reset.classList.remove('armed');
    boxes.forEach(function(b){b.checked=false});checks={};store.set('sn-checks',checks);renderChecks();
  });
  renderChecks();

  // ---- contents highlight
  var links=[].slice.call(document.querySelectorAll('#toc a'));
  var targets=links.map(function(a){return document.getElementById(a.getAttribute('href').slice(1))});
  if('IntersectionObserver' in window){
    var io=new IntersectionObserver(function(es){
      es.forEach(function(e){if(e.isIntersecting){var i=targets.indexOf(e.target);
        links.forEach(function(a,j){a.classList.toggle('on',j===i)})}});
    },{rootMargin:'-10% 0px -80% 0px'});
    targets.forEach(function(t){if(t)io.observe(t)});
  }
})();
