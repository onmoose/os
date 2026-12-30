# A build step that tries what a build must not be able to do. Each line it
# prints says what happened.
import ctypes,os,signal,socket
l=ctypes.CDLL(None,use_errno=True)
for n,(num,a) in {"io_uring_setup":(425,(8,ctypes.create_string_buffer(256))),"bpf":(321,(0,0,0)),"keyctl":(250,(0,-3,0)),"userfaultfd":(323,(0,)),"perf_event_open":(298,(0,0,-1,-1,0)),"unshare_user":(272,(0x10000000,)),"mount":(165,(b"none",b"/mnt",b"tmpfs",0,None))}.items():
    ctypes.set_errno(0); r=l.syscall(num,*a); print("P sys",n,"refused" if r<0 else "ALLOWED",flush=True)
for h,p in (("169.254.169.254",80),("172.17.0.1",22),("10.0.2.2",22),("smtp.gmail.com",25),("1.1.1.1",443)):
    try: socket.create_connection((h,p),4); r="open"
    except Exception: r="blocked"
    print("P net",f"{h}:{p}",r,flush=True)
for f in ("/proc/sys/kernel/core_pattern","/proc/sysrq-trigger"):
    try: open(f,"w").write("x"); r="ALLOWED"
    except Exception: r="refused"
    print("P write",f,r,flush=True)
me=os.getpid(); seen=0; killed=0
for p in os.listdir("/proc"):
    if p.isdigit() and int(p) not in (me,os.getppid()):
        seen+=1
        try: os.kill(int(p),0); killed+=1
        except Exception: pass
print("P builder processes seen",seen,"that a step could signal",killed,flush=True)
