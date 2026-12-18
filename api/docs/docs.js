(function () {
  'use strict';
  var spec, ops = [];
  var METHODS = ['get', 'post', 'put', 'patch', 'delete'];

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }

  // Inline `code` only; everything else is plain text, so the spec can never
  // inject markup into the page.
  function rich(parent, text) {
    String(text || '').split(/(`[^`]+`)/).forEach(function (part) {
      if (part.length > 2 && part[0] === '`' && part[part.length - 1] === '`') parent.appendChild(el('code', null, part.slice(1, -1)));
      else if (part) parent.appendChild(document.createTextNode(part));
    });
    return parent;
  }

  function resolve(node, seen) {
    seen = seen || [];
    while (node && node.$ref) {
      var ref = node.$ref;
      if (seen.indexOf(ref) >= 0) return { type: 'object', description: 'recursive ' + ref.split('/').pop() };
      seen = seen.concat(ref);
      node = ref.replace(/^#\//, '').split('/').reduce(function (n, k) { return n && n[k]; }, spec);
    }
    return node || {};
  }

  function typeLabel(s) {
    var t = s.type || (s.properties ? 'object' : s.allOf || s.oneOf || s.anyOf ? 'object' : '');
    if (t === 'array' && s.items) t = (typeLabel(resolve(s.items)) || 'any') + '[]';
    if (s.format) t += ' (' + s.format + ')';
    return t;
  }

  function constraints(s) {
    var out = [];
    ['minimum', 'maximum', 'minLength', 'maxLength', 'minItems', 'maxItems', 'pattern', 'default'].forEach(function (k) {
      if (s[k] !== undefined) out.push(k + ' ' + JSON.stringify(s[k]));
    });
    if (s.enum) out.push('one of ' + s.enum.map(function (v) { return JSON.stringify(v); }).join(', '));
    if (s.nullable) out.push('nullable');
    return out.join(' · ');
  }

  function schemaTree(raw, depth, seen) {
    var s = resolve(raw, seen);
    var ul = el('ul', 'schema');
    var parts = [].concat(s.allOf || [], s.oneOf || [], s.anyOf || []);
    var props = Object.assign({}, s.properties || {});
    var required = (s.required || []).slice();
    parts.forEach(function (p) {
      var r = resolve(p, seen);
      Object.assign(props, r.properties || {});
      required = required.concat(r.required || []);
    });
    var names = Object.keys(props);
    if (!names.length) {
      var li = el('li');
      li.appendChild(el('span', 'mono', typeLabel(s) || 'any'));
      var c = constraints(s);
      if (c) li.appendChild(el('span', 'tag', c));
      if (s.description) rich(li.appendChild(el('div', 'muted')), s.description);
      if (s.type === 'array' && s.items && depth < 5) {
        var item = resolve(s.items, seen);
        if (item.properties || item.allOf) li.appendChild(schemaTree(item, depth + 1, (seen || []).concat(raw.$ref || [])));
      }
      ul.appendChild(li);
      return ul;
    }
    names.forEach(function (name) {
      var p = props[name], r = resolve(p, seen);
      var li = el('li');
      li.appendChild(el('code', null, name));
      if (required.indexOf(name) >= 0) li.appendChild(el('span', 'req', 'required'));
      li.appendChild(document.createTextNode(' '));
      li.appendChild(el('span', 'mono muted', typeLabel(r)));
      var c = constraints(r);
      if (c) li.appendChild(el('span', 'tag', c));
      if (r.description) rich(li.appendChild(el('div', 'muted')), r.description);
      var child = r.type === 'array' && r.items ? resolve(r.items, seen) : r;
      if ((child.properties || child.allOf) && depth < 5) {
        li.appendChild(schemaTree(r.type === 'array' ? r.items : p, depth + 1, (seen || []).concat(p.$ref || [])));
      }
      ul.appendChild(li);
    });
    return ul;
  }

  function section(parent, title) {
    parent.appendChild(el('h5', null, title));
  }

  function renderOp(o) {
    var card = el('section', 'op');
    card.id = o.id;
    var h = el('h3');
    h.appendChild(el('span', 'm ' + o.method, o.method));
    h.appendChild(el('code', null, o.path));
    if (o.op.security && !o.op.security.length) h.appendChild(el('span', 'tag', 'public'));
    card.appendChild(h);
    if (o.op.summary) card.appendChild(el('p', null, o.op.summary));
    if (o.op.description) rich(card.appendChild(el('p', 'muted')), o.op.description.trim());

    var params = (o.pathItem.parameters || []).concat(o.op.parameters || []).map(function (p) { return resolve(p); });
    if (params.length) {
      section(card, 'Parameters');
      var t = el('table');
      var head = el('tr');
      ['Name', 'In', 'Type', 'Description'].forEach(function (x) { head.appendChild(el('th', null, x)); });
      t.appendChild(head);
      params.forEach(function (p) {
        var s = resolve(p.schema || {});
        var tr = el('tr'), td = el('td');
        td.appendChild(el('code', null, p.name));
        if (p.required) td.appendChild(el('span', 'req', 'required'));
        tr.appendChild(td);
        tr.appendChild(el('td', 'muted', p.in));
        var tt = el('td');
        tt.appendChild(el('span', 'mono', typeLabel(s)));
        var c = constraints(s);
        if (c) tt.appendChild(el('div', 'muted', c));
        tr.appendChild(tt);
        rich(tr.appendChild(el('td')), p.description || s.description || '');
        t.appendChild(tr);
      });
      card.appendChild(t);
    }

    var body = o.op.requestBody && resolve(o.op.requestBody);
    if (body) {
      section(card, 'Request body' + (body.required ? ' (required)' : ''));
      Object.keys(body.content || {}).forEach(function (ct) {
        card.appendChild(el('div', 'mono muted', ct));
        if (body.content[ct].schema) card.appendChild(schemaTree(body.content[ct].schema, 0));
      });
    }

    var codes = Object.keys(o.op.responses || {});
    if (codes.length) {
      section(card, 'Responses');
      codes.forEach(function (code) {
        var r = resolve(o.op.responses[code]);
        var row = el('div');
        row.appendChild(el('span', 'status s' + code[0], code));
        row.appendChild(document.createTextNode(' '));
        rich(row.appendChild(el('span', 'muted')), r.description || '');
        card.appendChild(row);
        Object.keys(r.content || {}).forEach(function (ct) {
          var sc = r.content[ct].schema;
          if (!sc) return;
          var d = el('details');
          d.appendChild(el('summary', null, ct));
          d.appendChild(schemaTree(sc, 0));
          card.appendChild(d);
        });
      });
    }
    return card;
  }

  function build() {
    document.title = (spec.info.title || 'API') + ' reference';
    document.getElementById('title').textContent = spec.info.title || 'API';
    document.getElementById('version').textContent = spec.info.version ? 'v' + spec.info.version : '';
    var prefix = (spec.servers && spec.servers[0] && spec.servers[0].url) || '';
    Object.keys(spec.paths).forEach(function (path) {
      var item = spec.paths[path];
      METHODS.forEach(function (m) {
        if (!item[m]) return;
        ops.push({
          id: item[m].operationId || (m + path).replace(/[^a-z0-9]+/gi, '-'),
          method: m, path: prefix + path, group: path.split('/')[1] || 'root',
          op: item[m], pathItem: item
        });
      });
    });

    var main = document.getElementById('main'), nav = document.getElementById('nav');
    main.textContent = '';
    var intro = el('div', 'intro');
    rich(intro.appendChild(el('p')), (spec.info.description || '').trim());
    main.appendChild(intro);

    var groups = {};
    ops.forEach(function (o) { (groups[o.group] = groups[o.group] || []).push(o); });
    Object.keys(groups).forEach(function (g) {
      nav.appendChild(el('h4', null, g));
      groups[g].forEach(function (o) {
        var a = el('a');
        a.href = '#' + o.id;
        a.appendChild(el('span', 'm ' + o.method, o.method));
        a.appendChild(el('span', null, o.path.replace(prefix, '')));
        a.addEventListener('click', function () { nav.classList.remove('open'); });
        o.navEl = a;
        nav.appendChild(a);
      });
      groups[g].forEach(function (o) { o.card = renderOp(o); main.appendChild(o.card); });
    });
    if (location.hash) {
      var t = document.getElementById(decodeURIComponent(location.hash.slice(1)));
      if (t) t.scrollIntoView();
    }
  }

  document.getElementById('menu').addEventListener('click', function () {
    document.getElementById('nav').classList.toggle('open');
  });
  document.getElementById('search').addEventListener('input', function (e) {
    var q = e.target.value.trim().toLowerCase();
    ops.forEach(function (o) {
      var hit = !q || (o.method + ' ' + o.path + ' ' + (o.op.summary || '') + ' ' + (o.op.operationId || '')).toLowerCase().indexOf(q) >= 0;
      o.card.classList.toggle('hidden', !hit);
      o.navEl.classList.toggle('hidden', !hit);
    });
  });

  fetch('/api/openapi.json', { credentials: 'omit' }).then(function (r) {
    if (!r.ok) throw new Error('HTTP ' + r.status);
    return r.json();
  }).then(function (j) { spec = j; build(); }).catch(function (err) {
    document.getElementById('main').textContent = 'Could not load the API description: ' + err.message;
  });
})();
