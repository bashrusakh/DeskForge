"""Check actual captured pixels, not RustDesk log messages or UI labels."""
import io,subprocess,sys
from PIL import Image
image=Image.open(io.BytesIO(subprocess.check_output(["import","-window","root","png:-"]))).convert("RGB")
target={"green":(32,192,80),"purple":(160,32,208),"blue":(32,96,208)}[sys.argv[1]]
matches=[]
for y in range(0,image.height,8):
    for x in range(0,image.width,8):
        if all(abs(a-b)<=32 for a,b in zip(image.getpixel((x,y)),target)):
            matches.append((x,y))
ratio=len(matches)/((image.width//8)*(image.height//8))
if ratio<.15:
    print("no matching screen",ratio,"center pixel",image.getpixel((image.width//2,image.height//2)))
    sys.exit(1)
xs,ys=zip(*matches)
print(sum(xs)//len(xs),sum(ys)//len(ys),round(ratio,3))
