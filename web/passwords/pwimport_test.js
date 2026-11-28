// Password import (internal/server/webassets/pwimport.mjs).
// Run with: cd web && deno test --no-check --allow-env
import { assertEquals } from '../docs/testutil.js';
import { parseCSV, importEntries, entryKey, strength } from '../../internal/server/webassets/pwimport.mjs';

const imp = (csv) => importEntries(parseCSV(csv));

Deno.test('csv quotes, newlines, BOM, CRLF', () => {
  const rows = parseCSV('﻿a,b\r\n"x, y","line1\nline2"\r\n"say ""hi""",\r\n\r\n');
  assertEquals(rows, [['a', 'b'], ['x, y', 'line1\nline2'], ['say "hi"', '']]);
});

Deno.test('csv delimiters and unterminated quote', () => {
  assertEquals(parseCSV('a;b\n1;2'), [['a', 'b'], ['1', '2']]);
  assertEquals(parseCSV('a\tb\n1\t2'), [['a', 'b'], ['1', '2']]);
  let err = null;
  try { parseCSV('a,b\n"x,y'); } catch (e) { err = e; }
  assertEquals(!!err, true);
});

Deno.test('chrome export', () => {
  const r = imp('name,url,username,password,note\nGitHub,https://github.com/login,me,s3cret,work\n');
  assertEquals(r.format, 'Chrome, Edge or Brave');
  assertEquals(r.entries[0], { label: 'GitHub', username: 'me', password: 's3cret', url: 'https://github.com/login', notes: 'work', folder: '', favorite: false, customFields: [] });
});

Deno.test('bitwarden export with totp, fields and folder', () => {
  const r = imp('folder,favorite,type,name,notes,fields,reprompt,login_uri,login_username,login_password,login_totp\n' +
    'Work,1,login,Mail,,"pin: 1234\nteam: a",0,https://mail.example,me,pw,JBSWY3DP\n' +
    ',,note,Wifi,the code,,0,,,,\n');
  assertEquals(r.format, 'Bitwarden');
  const [a, b] = r.entries;
  assertEquals([a.folder, a.favorite, a.username, a.url], ['Work', true, 'me', 'https://mail.example']);
  assertEquals(a.customFields, [
    { label: 'One-time password', type: 'secret', value: 'JBSWY3DP' },
    { label: 'pin', type: 'text', value: '1234' }, { label: 'team', type: 'text', value: 'a' }]);
  assertEquals(b.label, 'Wifi (note)');
});

Deno.test('lastpass, firefox, 1password, keepass', () => {
  let r = imp('url,username,password,totp,extra,name,grouping,fav\nhttp://sn,,,,secret note,Memo,Notes,0\nhttps://a.example,u,p,,,A,Shopping,1\n');
  assertEquals(r.format, 'LastPass');
  assertEquals([r.entries[0].url, r.entries[1].folder, r.entries[1].favorite], ['', 'Shopping', true]);
  r = imp('url,username,password,httpRealm,formActionOrigin,guid\nhttps://www.example.org,u,p,,,{1}\n');
  assertEquals([r.format, r.entries[0].label], ['Firefox', 'example.org']);
  r = imp('Title,Url,Username,Password,OTPAuth,Favorite,Archived,Tags,Notes\nBank,https://bank.example,me,pw,otpauth://totp/x?secret=A,true,,,n\n');
  assertEquals([r.format, r.entries[0].favorite, r.entries[0].customFields.length], ['1Password', true, 1]);
  r = imp('"Group","Title","Username","Password","URL","Notes"\n"Root/Web","Forum","me","pw","https://f.example","x"\n');
  assertEquals([r.format, r.entries[0].folder], ['KeePass', 'Root/Web']);
});

Deno.test('not a password export, empty rows', () => {
  let err = null;
  try { imp('a,b\n1,2'); } catch (e) { err = e; }
  assertEquals(!!err, true);
  assertEquals(imp('name,url,username,password\n,,,\nX,,,p\n').entries.length, 1);
  assertEquals(imp('name,url,username,password\n,,,\n').skipped, 1);
});

Deno.test('keys and strength', () => {
  const e = { label: 'A', username: 'U', url: '', password: 'p' };
  assertEquals(entryKey(e), entryKey({ ...e, label: ' a ' }));
  assertEquals(strength('abc') < strength('correct-Horse-battery-9!'), true);
  assertEquals(strength(''), 0);
});
