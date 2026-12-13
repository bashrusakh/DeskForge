import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';
const dir = new URL('../api/resources/web/', import.meta.url);
const script = readFileSync(new URL('auth.js', dir), 'utf8');
const sandbox = {URL, AbortController, setTimeout, clearTimeout, navigator: {language: 'en'}};
vm.runInNewContext(script, sandbox);
const login = sandbox.deskforgeCompleteLogin;
const base = 'https://deskforge.example';
const session = {type:'access_token', access_token:'issued-token', user:{name:'alice'}};
const challenge = {type:'email_check', tfa_type:'tfa_check', access_token:'', secret:'a'.repeat(64), user:{name:'alice'}};
const unexpected = () => {throw Error('unexpected operation')};
const good = async () => ({ok:true,json:async()=>session});
test('normal login and errors never prompt or send an extra request', async () => {
    assert.equal(await login(JSON.stringify(session), base, unexpected, unexpected), JSON.stringify(session));
    assert.deepEqual(JSON.parse(await login('{"error":"denied"}', base, unexpected, unexpected)), {error:'denied'});
});
test('challenge waits for factor and sends only the protocol fields', async () => {
    let calls=0;
    const result = await login(JSON.stringify(challenge), base, async verify => {
        assert.equal(calls,0);
        return verify('123456');
    }, async (url, opts) => {
        calls++;
        assert.equal(url, base+'/api/login');
        assert.equal(opts.redirect,'error');
        assert.equal(opts.cache,'no-store');
        assert.deepEqual(JSON.parse(opts.body), {type:'email_code',tfaCode:'123456',secret:challenge.secret});
        return good();
    });
    assert.equal(calls,1);
    assert.deepEqual(JSON.parse(result),session);
});
test('invalid input, rejected response, and recovery code retry', async () => {
    let calls=0;
    const result=await login(JSON.stringify(challenge),base,async verify=>{
        await assert.rejects(verify('bad'));
        await assert.rejects(verify('123456'));
        return verify('b'.repeat(32));
    },async (_url,opts)=>{
        calls++;
        if(calls===1)return {ok:false};
        assert.equal(JSON.parse(opts.body).tfaCode,'b'.repeat(32));
        return good();
    });
    assert.equal(calls,2);
    assert.deepEqual(JSON.parse(result),session);
});
test('cancel, malformed or unexpected response never returns a token or user', async()=>{
    const cancelled=await login(JSON.stringify(challenge),base,async()=>null,unexpected);
    assert.ok(JSON.parse(cancelled).error);
    for(const body of [{...challenge,access_token:'unexpected'},{...challenge,secret:''},{type:'access_token',access_token:''},{type:'unknown'}]){
        assert.ok(JSON.parse(await login(JSON.stringify(body),base,unexpected,unexpected)).error);
    }
    const invalid=await login(JSON.stringify(challenge),base,async verify=>verify('123456'),async()=>({ok:true,json:async()=>challenge}));
    assert.ok(JSON.parse(invalid).error);
});
test('served bundle awaits adapter before legacy session parser, with versioned assets',()=>{
    const dart=readFileSync(new URL('main.dart.js',dir),'utf8');
    new vm.Script(dart);
    assert.match(dart,/return A\.L\(A\.h8\(window\.deskforgeCompleteLogin\(/);
    assert.match(dart,/case 8:i=A\.aRo\(d\)/);
    const html=readFileSync(new URL('index.html',dir),'utf8');
    assert.match(html,/auth\.js\?v=deskforge-mfa-3/);
    assert.match(html,/main\.dart\.js\?v=deskforge-mfa-3/);
    const dist=readFileSync(new URL('js/dist/index.js',dir),'utf8');
    assert.doesNotMatch(dist,/console\.log\("getServerConf",/);
    assert.doesNotMatch(dist,/myconsole\("(?:setByName|getByName)",/);
});

test('legacy menu exposes login when the API address is nonempty',()=>{
    const dart=readFileSync(new URL('main.dart.js',dir),'utf8');
    // Exercise the shipped menu builder, not a rewritten predicate.
    const menu=dart.match(/A\.aB8\.prototype=\{[\s\S]*?\$S:514\}/);
    assert.ok(menu, 'legacy menu builder missing');
    let api=base;
    const A={a:values=>values, ac:value=>value, aq:value=>value,
        eS:(label,_enabled,key)=>({label,key}), aDY:()=>api, aB8:{}};
    const B={c:{O:(left,right)=>left.concat(right)},
        d:{v:(value,part)=>value.includes(part)}};
    vm.runInNewContext(menu[0],{A,B,t:{S5:null,N:null}});
    const items=user=>Array.from(A.aB8.prototype.$1.call({a:user},null),item=>item.label);
    assert.ok(items(null).includes('Login'));
    assert.ok(!items(null).includes('Logout (alice)'));
    assert.ok(items('alice').includes('Logout (alice)'));
    assert.ok(!items('alice').includes('Login'));
    api='';
    assert.ok(!items(null).includes('Login'));
    assert.ok(!items('alice').includes('Logout (alice)'));
});

test('terminal MFA failures are distinguished from wrong codes', async()=> {
    for (const [kind, expected] of [['blocked', /lockout/], ['expired', /expired/]]) {
        const result = await login(JSON.stringify(challenge), base, async verify=>verify('123456'),
            async()=>({ok:false,json:async()=>({mfa_error:kind,error:'server detail'})}));
        assert.match(JSON.parse(result).error, expected);
    }
});
