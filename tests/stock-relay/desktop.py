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
    if event.char=="a":
        Path("/tmp/remote-input-received").write_text("a")
        root.configure(bg="#a020d0")
        label.configure(bg="#a020d0",text="Remote input received")
root.bind("<KeyPress>",key)
root.bind("<Button-1>",lambda e: root.focus_force())
root.after(500,root.focus_force)
root.mainloop()
