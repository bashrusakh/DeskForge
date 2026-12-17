"""Check actual captured pixels, not RustDesk log messages or UI labels."""
import sys
from PIL import ImageGrab
image=ImageGrab.grab().convert("RGB")
target=(32,192,80) if sys.argv[1]=="green" else (160,32,208)
matches=[]
for y in range(0,image.height,8):
    for x in range(0,image.width,8):
        if all(abs(a-b)<=32 for a,b in zip(image.getpixel((x,y)),target)):
            matches.append((x,y))
ratio=len(matches)/((image.width//8)*(image.height//8))
if ratio<.15:
    print("no matching screen",ratio)
    sys.exit(1)
xs,ys=zip(*matches)
print(sum(xs)//len(xs),sum(ys)//len(ys),round(ratio,3))
