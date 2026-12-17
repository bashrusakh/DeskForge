"""Official unchanged RustDesk binaries in two isolated X11 desktops.
A successful test requires image delivery, remote keyboard input, image update,
and an actual HBBR TCP connection from each client. No synthetic client.
"""
import contextlib, json, os, pathlib, re, secrets, subprocess, tempfile, time

def sh(*args,check=True,**kw):
    return subprocess.run(args,check=check,text=True,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,**kw)
def docker(*args,check=True):
    return sh("docker",*args,check=check)
def until(fn,seconds,description):
    end=time.monotonic()+seconds
    last=None
    while time.monotonic()<end:
        last=fn()
        if last:return last
        time.sleep(1)
    raise RuntimeError(f"timeout: {description}, last={last}")
def exec_ui(name,command):
    return docker("exec",name,"bash","-c","source /tmp/session.env; "+command,check=False)
SCREEN_ERRORS={}
def screen(name,color):
    p=exec_ui(name,"python3 /e2e/pixel.py "+color)
    if p.returncode==0:
        return p.stdout.strip()
    SCREEN_ERRORS[name]=p.stdout.strip()
def relay_legs():
    s=sh("ss","-Htn","state","established","( sport = :21117 )").stdout
    return tuple(bool(re.search(re.escape(ip)+r"\]?:\d+",s)) for ip in ("172.31.97.10","172.31.97.11"))
def relay_established():
    return all(relay_legs())
def cleanup():
    docker("rm","-f","relay-e2e-target","relay-e2e-controller",check=False)
def run(relay,renderer):
    print(json.dumps({"relay":relay,"renderer":renderer,"stage":"start"}),flush=True)
    SCREEN_ERRORS.clear()
    cleanup()
    with tempfile.TemporaryDirectory() as tmp,open(tmp+"/hbbs.log","w+") as hbbslog,open(tmp+"/hbbr.log","w+") as hbbrlog:
        env=dict(os.environ,RUST_LOG="debug",ALWAYS_USE_RELAY="Y")
        env.pop("DESKFORGE_NATIVE_STATE_FILE",None)
        hbbs=subprocess.Popen(["/tmp/hbbs","-r","172.31.97.1:21117","-k","-"],cwd=tmp,env=env,stdout=hbbslog,stderr=hbbslog)
        hbbr=None
        password=secrets.token_urlsafe(12)
        try:
            pub=pathlib.Path(tmp,"id_ed25519.pub")
            until(lambda:pub.is_file() and pub.stat().st_size>0,30,"HBBS signing key")
            key=pub.read_text().strip()
            hbbr=subprocess.Popen([relay,"-k",key],cwd=tmp,env=env,stdout=hbbrlog,stderr=hbbrlog)
            until(lambda:"LISTEN" in sh("ss","-ltn","( sport = :21117 )").stdout,30,"HBBR listener")
            for role,ip,id_ in [("target","172.31.97.10","987654321"),("controller","172.31.97.11","987654322")]:
                docker("run","-d","--name","relay-e2e-"+role,"--network","relay-e2e","--ip",ip,"--shm-size=256m",
                       "-e","TEST_ROLE="+role,"-e","TEST_RENDERER="+renderer,"-e","TEST_ID="+id_,"-e","TEST_HOST=172.31.97.1",
                       "-e","TEST_KEY="+key,"-e","TEST_PASSWORD="+password,"stock-rustdesk-e2e")
            until(lambda:exec_ui("relay-e2e-target", "xdotool search --onlyvisible --name \"Relay E2E target\" windowactivate --sync").returncode==0,30,"target application window")
            until(lambda:screen("relay-e2e-target","green"),45,"target X11 desktop")
            until(lambda:exec_ui("relay-e2e-controller","xdotool search --onlyvisible --name RustDesk").returncode==0,60,"controller application window")
            # Wait for the target to be registered in the real HBBS database.
            def registered():
                import sqlite3
                for path in pathlib.Path(tmp).glob("*.sqlite*"):
                    if path.name.endswith(("-wal","-shm")):continue
                    try:
                        with sqlite3.connect("file:"+str(path)+"?mode=ro",uri=True) as db:
                            if db.execute("SELECT COUNT(*) FROM peer WHERE id=?",("987654321",)).fetchone()[0]:return True
                    except sqlite3.Error:pass
                return False
            until(registered,60,"stock client registered at HBBS")
            # The official CLI forces the real relay path.
            docker("exec","-d","relay-e2e-controller","bash","-c",
                   'source /tmp/session.env; exec rustdesk --connect 987654321 --password "$TEST_PASSWORD" --relay')
            xy=until(lambda:screen("relay-e2e-controller","green"),90,"remote desktop pixels at controller")
            def renderer_sessions():
                result=exec_ui("relay-e2e-controller","find ~/.local/share/logs -type f -name '*.log' -exec grep -h -F 'use texture render:' {} +")
                expected="true" if renderer=="texture" else "false"
                return result.stdout.count("use texture render: "+expected)
            first_sessions=until(renderer_sessions,10,"requested stock renderer active")
            assert relay_established(),"desktop was not relayed through HBBR"
            x,y,_=xy.split()
            p=exec_ui("relay-e2e-controller",f"xdotool mousemove {x} {y} click 1 key a")
            assert p.returncode==0
            until(lambda:docker("exec","relay-e2e-target","test","-f","/tmp/remote-input-received",check=False).returncode==0,20,"remote keyboard event on target")
            assert docker("exec","relay-e2e-target","cat","/tmp/remote-input-received").stdout=="a"
            until(lambda:screen("relay-e2e-controller","purple"),30,"updated remote pixels after input")
            assert relay_established(),"relay disconnected during input"
            # A normal user-initiated window close must reach the controlled
            # application as CloseReason, not merely as a TCP reset.
            def close_reasons():
                p=exec_ui("relay-e2e-target", "find ~/.local/share/logs -type f -name '*.log' -exec grep -h -F 'receive close reason:' {} +")
                assert docker("inspect","-f","{{.State.Running}}","relay-e2e-target").stdout.strip()=="true","target desktop container stopped"
                return p.stdout.count("receive close reason:")
            before=close_reasons()
            title=exec_ui("relay-e2e-controller","xdotool getactivewindow getwindowname")
            print("closing active remote window:",title.stdout.strip())
            assert title.returncode==0 and "987654321" in title.stdout and "Remote Desktop" in title.stdout
            # A keyboard shortcut can be forwarded to the remote desktop.
            # Send the actual EWMH window-close request to the local window.
            local_id=exec_ui("relay-e2e-controller","xdotool getactivewindow")
            assert local_id.returncode==0 and local_id.stdout.strip().isdigit()
            result=exec_ui("relay-e2e-controller","wmctrl -ic "+local_id.stdout.strip())
            assert result.returncode==0,result.stdout
            until(lambda:not any(relay_legs()),20,"both relay legs disconnected")
            assert docker("inspect","-f","{{.State.Running}}","relay-e2e-target").stdout.strip()=="true"
            assert screen("relay-e2e-target","purple"),"remote desktop changed or died during local close"
            until(lambda:close_reasons()>before,30,"explicit CloseReason received by controlled RustDesk")
            docker("exec","-d","relay-e2e-controller","bash","-c",
                   'source /tmp/session.env; exec rustdesk --connect 987654321 --password "$TEST_PASSWORD" --relay')
            # The second relay pair and peer-info (and 1.5.5's first video
            # frame) were present in the failed baseline run. Explicitly
            # activate the local reused remote window rather than assuming
            # the X11 root capture shows it on top of the main window.
            until(relay_established,30,"new relay TCP legs")
            def remote_window():
                result=exec_ui("relay-e2e-controller","wmctrl -l")
                if result.returncode:
                    return None
                for line in result.stdout.splitlines():
                    fields=line.split(maxsplit=3)
                    if len(fields)==4 and "987654321" in fields[3] and "Remote Desktop" in fields[3]:
                        return fields[0]
                return None
            window=until(remote_window,30,"reopened remote window")
            print("reconnected local windows:",exec_ui("relay-e2e-controller","wmctrl -l").stdout)
            result=exec_ui("relay-e2e-controller","wmctrl -ia "+window)
            assert result.returncode==0,result.stdout
            until(lambda:exec_ui("relay-e2e-controller","xdotool getactivewindow").stdout.strip()==str(int(window,16)),10,"reopened remote window active")
            assert screen("relay-e2e-target","purple"),"controlled desktop no longer purple"
            until(lambda:renderer_sessions()>first_sessions,15,"new session using requested renderer")
            # Keep the initial image observation separate from the relay
            # reconnect assertion. A static desktop may not redraw the
            # newly attached texture in this Xvfb environment.
            initial_image=False
            try:
                until(lambda:screen("relay-e2e-controller","purple") if relay_established() else None,5,"initial reconnect image")
                initial_image=True
            except RuntimeError:
                pass
            # Exercise new content after every reconnect, irrespective of
            # renderer or initial static-image result. The stock client can
            # block input until its first-image UI initialization finishes.
            assert docker("exec","relay-e2e-target","cat","/tmp/remote-input-received").stdout=="a"
            assert relay_established()
            local=exec_ui("relay-e2e-target",'xdotool search --onlyvisible --name "Relay E2E target" windowactivate --sync key c')
            assert local.returncode==0,local.stdout
            until(lambda:screen("relay-e2e-target","blue"),10,"fresh local target image")
            xy=until(lambda:screen("relay-e2e-controller","blue") if relay_established() else None,30,"fresh image through reconnected relay")
            assert docker("exec","relay-e2e-target","cat","/tmp/remote-input-received").stdout=="a","local display update changed input oracle"
            x,y,_=xy.split()
            result=exec_ui("relay-e2e-controller",f"xdotool mousemove {x} {y} click 1 key b")
            assert result.returncode==0,result.stdout
            until(lambda:docker("exec","relay-e2e-target","cat","/tmp/remote-input-received",check=False).stdout=="b",20,"new remote keyboard input after reconnect")
            print(json.dumps({"stock_client":os.environ["VERSION"],"relay":relay,"renderer":renderer,"initial_reconnect_image":initial_image,"new_remote_input":"pass"}))
            until(lambda:screen("relay-e2e-target","green"),10,"target changed after new input")
            until(lambda:screen("relay-e2e-controller","green"),30,"fresh remote pixels caused by new input")
            assert relay_established()
            print(json.dumps({"stock_client":os.environ["VERSION"],"relay":relay,"renderer":renderer,"desktop":"pass","remote_keyboard":"pass","updated_pixels":"pass","relay_tcp_both_legs":"pass","close_reason":"pass","initial_reconnect_image":initial_image,"reconnect_and_new_input":"pass","fresh_remote_pixels":"pass"}))
        finally:
            print("screen diagnostics",SCREEN_ERRORS)
            for role in ("target","controller"):
                print(role+" windows:",exec_ui("relay-e2e-"+role,"wmctrl -lG; xdotool getactivewindow getwindowname").stdout)
            for role in ("target","controller"):
                name="relay-e2e-"+role
                print(name,docker("logs","--tail","80",name,check=False).stdout[-8000:].replace(password,"[test password]"))
                print(exec_ui(name,"xdotool search --onlyvisible --name \".*\" getwindowname %@; cat /tmp/xvfb.log /tmp/openbox.log; test -f /tmp/rustdesk.log && tail -n 15 /tmp/rustdesk.log").stdout[-4000:])
                p=exec_ui(name,"find ~/.local/share/logs -type f -name '*.log' -exec tail -n 25 {} \\;")
                print(p.stdout[-6000:].replace(password,"[test password]"))
            cleanup()
            for proc in (hbbr,hbbs):
                if proc is not None:
                    proc.terminate()
                    try:proc.wait(timeout=5)
                    except subprocess.TimeoutExpired:proc.kill();proc.wait()
            for f in (hbbslog,hbbrlog):
                f.seek(0)
                print(f.read()[-6000:].replace(password,"[test password]"))

docker("network","create","--internal","--subnet","172.31.97.0/24","--gateway","172.31.97.1","relay-e2e")
try:
    failures=[]
    # Same official binary, protocol and acceptance checks, two supported
    # local renderer settings. Keep failures visible for either setting.
    for renderer in ("software","texture"):
        order=("/tmp/hbbr-base","/tmp/hbbr-head","/tmp/hbbr-head","/tmp/hbbr-base") if renderer=="software" else ("/tmp/hbbr-head","/tmp/hbbr-base","/tmp/hbbr-base","/tmp/hbbr-head")
        for relay in order:
            try:
                run(relay,renderer)
            except Exception as e:
                import traceback
                traceback.print_exc()
                failures.append((renderer,relay,repr(e)))
    print(json.dumps({"failures":failures}))
    assert not failures,failures
finally:
    cleanup()
    docker("network","rm","relay-e2e",check=False)
