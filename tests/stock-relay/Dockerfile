FROM ubuntu:24.04
ENV DEBIAN_FRONTEND=noninteractive
COPY rustdesk.deb /tmp/rustdesk.deb
RUN apt-get update && apt-get install -y --no-install-recommends /tmp/rustdesk.deb \
    xvfb xauth x11-utils x11-xserver-utils openbox xdotool wmctrl dbus-x11 \
    python3 python3-tk python3-pil.imagetk iproute2 libgl1-mesa-dri \
    fonts-dejavu-core pulseaudio libegl1 libegl-mesa0 libgles2 imagemagick at-spi2-core libayatana-appindicator3-1 && rm -rf /var/lib/apt/lists/* /tmp/rustdesk.deb
RUN useradd -m -s /bin/bash tester
COPY session.sh desktop.py pixel.py /e2e/
RUN chmod 755 /e2e/session.sh
USER tester
ENTRYPOINT ["/e2e/session.sh"]
