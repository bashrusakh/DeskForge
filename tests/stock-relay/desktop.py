"""A real X11 desktop application; record only actual keyboard input."""
import tkinter as tk
from pathlib import Path
root=tk.Tk()
root.title("Relay E2E target")
root.attributes("-fullscreen",True)
root.configure(bg="#20c050")
label=tk.Label(root,text="Relay E2E target",bg="#20c050",fg="white",font=("Sans",30))
label.pack(expand=True)
def key(event):
    if event.char=="c":
        root.configure(bg="#2060d0")
        label.configure(bg="#2060d0",text="Local display update")
    elif event.char in ("a","b"):
        Path("/tmp/remote-input-received").write_text(event.char)
        color="#a020d0" if event.char=="a" else "#20c050"
        root.configure(bg=color)
        label.configure(bg=color,text="Remote input received")
root.bind("<KeyPress>",key)
root.bind("<Button-1>",lambda e: root.focus_force())
root.after(500,root.focus_force)
root.mainloop()
