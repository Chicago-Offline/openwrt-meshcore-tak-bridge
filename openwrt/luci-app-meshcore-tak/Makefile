#
# LuCI interface for the MeshCore -> TAK bridge
#
# Build inside an OpenWrt SDK that has the luci feed installed:
#   cd <sdk> && make package/luci-app-meshcore-tak/compile V=s
#
include $(TOPDIR)/rules.mk

PKG_NAME:=luci-app-meshcore-tak
PKG_VERSION:=0.1.0
PKG_RELEASE:=1
PKG_LICENSE:=GPL-3.0-or-later
PKG_MAINTAINER:=Chicago Offline <https://chicagooffline.com>

LUCI_TITLE:=LuCI interface for the MeshCore to TAK bridge
LUCI_DESCRIPTION:=Web configuration for meshcore-tak-bridge: serial device, CoT TCP \
	listener, ATAK UDP multicast output, marker mapping and the self marker.
LUCI_DEPENDS:=+luci-base +meshcore-tak-bridge
LUCI_PKGARCH:=all

include $(TOPDIR)/feeds/luci/luci.mk

# call BuildPackage - OpenWrt buildroot signature
