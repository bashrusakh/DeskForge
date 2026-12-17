"""Official unchanged RustDesk binaries in two isolated X11 desktops.
A successful test requires image delivery, remote keyboard input, image update,
and an actual HBBR TCP connection from each client. No synthetic client.
"""
import contextlib, json, os, pathlib, re, secrets, subprocess, tempfile, time
from stock_metrics import capture, proc_stats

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
def relay_established():
    s=sh("ss","-Htn","state","established","( sport = :21117 )").stdout
    return all(re.search(re.escape(ip)+r"\]?:\d+",s) for ip in ("172.31.97.10","172.31.97.11"))
def cleanup():
    docker("rm","-f","relay-e2e-target","relay-e2e-controller",check=False)
def run(relay, label):
    cleanup()
    SCREEN_ERRORS.clear()
    with tempfile.TemporaryDirectory() as tmp,open(tmp+"/hbbs.log","w+") as hbbslog,open(tmp+"/hbbr.log","w+") as hbbrlog:
        env=dict(os.environ,RUST_LOG="debug",ALWAYS_USE_RELAY="Y")
        env.pop("DESKFORGE_NATIVE_STATE_FILE",None)
        started=time.monotonic()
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
                       "-e","TEST_ROLE="+role,"-e","TEST_ID="+id_,"-e","TEST_HOST=172.31.97.1",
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
            connect_started=time.monotonic()
            docker("exec","-d","relay-e2e-controller","bash","-c",
                   'source /tmp/session.env; exec rustdesk --connect 987654321 --password "$TEST_PASSWORD" --relay')
            xy=until(lambda:screen("relay-e2e-controller","green"),90,"remote desktop pixels at controller")
            assert relay_established(),"desktop was not relayed through HBBR"
            connect_seconds=time.monotonic()-connect_started
            input_started=time.monotonic()
            x,y,_=xy.split()
            p=exec_ui("relay-e2e-controller",f"xdotool mousemove {x} {y} click 1 key a")
            assert p.returncode==0
            until(lambda:docker("exec","relay-e2e-target","test","-f","/tmp/remote-input-received",check=False).returncode==0,20,"remote keyboard event on target")
            assert docker("exec","relay-e2e-target","cat","/tmp/remote-input-received").stdout=="a"
            until(lambda:screen("relay-e2e-controller","purple"),30,"updated remote pixels after input")
            assert relay_established(),"relay disconnected during input"
            print(json.dumps({"stock_client":os.environ["VERSION"],"relay":relay,"desktop":"pass","remote_keyboard":"pass","updated_pixels":"pass","relay_tcp_both_legs":"pass","connect_to_pixels_s":connect_seconds,"input_to_pixels_s":time.monotonic()-input_started,"duration_s":time.monotonic()-started,"hbbs":proc_stats(hbbs.pid),"hbbr":proc_stats(hbbr.pid)}))
        except Exception:
            # Preserve the actual display at failure, before destroying the clients.
            for role in ("target", "controller"):
                name = "relay-e2e-" + role
                p = exec_ui(name, "import -window root /tmp/failure.png")
                if p.returncode == 0:
                    docker("cp", name+":/tmp/failure.png", f"/tmp/stock-failure-{label}-{role}.png", check=False)
            raise
        finally:
            print("screen diagnostics",SCREEN_ERRORS)
            for role in ("target","controller"):
                name="relay-e2e-"+role
                print(name,docker("logs","--tail","40",name,check=False).stdout[-4000:])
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
    for round_no in range(int(os.environ.get("STOCK_ROUNDS", "1"))):
        order = ("base", "head") if round_no % 2 == 0 else ("head", "base")
        for version in order:
            relay = "/tmp/hbbr-" + version
            label = f"{round_no}-{version}"
            print(json.dumps({"test":"stock_attempt", "round":round_no, "relay":relay}), flush=True)
            try:
                with capture(relay):
                    run(relay, label)
            except Exception as e:
                import traceback
                traceback.print_exc()
                failures.append((label,relay,repr(e)))
    assert not failures,failures
finally:
    cleanup()
    docker("network","rm","relay-e2e",check=False)
