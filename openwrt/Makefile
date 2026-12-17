#
# MeshCore -> TAK bridge for OpenWrt
#
# Build inside an OpenWrt SDK or buildroot:
#   cp -r openwrt <sdk>/package/meshcore-tak-bridge
#   cd <sdk> && make package/meshcore-tak-bridge/compile V=s
#
# On OpenWrt 25.12+ this produces an .apk; on 23.x/24.x an .ipk. The package
# manager differs per release -- 25.12.6 on this hardware uses apk, not opkg.
#
include $(TOPDIR)/rules.mk

PKG_NAME:=meshcore-tak-bridge
PKG_VERSION:=0.1.0
PKG_RELEASE:=2

PKG_LICENSE:=GPL-3.0-or-later
PKG_LICENSE_FILES:=LICENSE
PKG_MAINTAINER:=Chicago Offline <https://chicagooffline.com>

PKG_SOURCE_PROTO:=git
PKG_SOURCE_URL:=https://github.com/Chicago-Offline/openwrt-meshcore-tak-bridge.git
PKG_SOURCE_DATE:=2026-12-14
PKG_SOURCE_VERSION:=39234e3150c61e2abe1978dc07ba219c207d42ff
PKG_MIRROR_HASH:=skip

PKG_BUILD_DEPENDS:=golang/host
PKG_BUILD_PARALLEL:=1

include $(INCLUDE_DIR)/package.mk

# GO_PKG must be set BEFORE golang-package.mk is included. That file guards its
# Build/Configure and Build/Compile assignments behind `ifneq ($(strip $(GO_PKG)),)`,
# evaluated at include time -- set it afterwards and the guard sees an empty value,
# the Go build steps are never installed, and the package silently falls through to
# OpenWrt's default `make -C $(PKG_BUILD_DIR)`, which dies with
# "No targets specified and no makefile found" on a Go source tree.
GO_PKG:=github.com/Chicago-Offline/openwrt-meshcore-tak-bridge
GO_PKG_LDFLAGS:=-s -w

include $(TOPDIR)/feeds/packages/lang/golang/golang-package.mk

define Package/meshcore-tak-bridge
  SECTION:=net
  CATEGORY:=Network
  SUBMENU:=Mesh networking
  TITLE:=MeshCore to TAK (Cursor on Target) bridge
  URL:=https://github.com/Chicago-Offline/openwrt-meshcore-tak-bridge
  DEPENDS:=+kmod-usb-acm +kmod-usb-serial-cp210x
endef

define Package/meshcore-tak-bridge/description
  Reads a MeshCore companion radio over USB serial and serves Cursor on Target
  to ATAK/WinTAK clients on the LAN. Mesh contacts become CoT markers: companion
  nodes map to person atoms, sensors to sensor atoms, repeaters and room servers
  to installation atoms. One radio feeds every client on the network.
endef

define Package/meshcore-tak-bridge/conffiles
/etc/config/meshcore-tak
endef

define Package/meshcore-tak-bridge/install
	$(INSTALL_DIR) $(1)/usr/bin
	$(INSTALL_BIN) $(GO_PKG_BUILD_BIN_DIR)/openwrt-meshcore-tak-bridge $(1)/usr/bin/meshcore-tak-bridge
	$(INSTALL_DIR) $(1)/etc/init.d
	$(INSTALL_BIN) ./files/meshcore-tak.init $(1)/etc/init.d/meshcore-tak
	$(INSTALL_DIR) $(1)/etc/config
	$(INSTALL_CONF) ./files/meshcore-tak.config $(1)/etc/config/meshcore-tak
	# kmod-usb-acm (via DEPENDS) already owns etc/modules.d/usb-acm;
	# shipping our own copy causes an apk ownership conflict on install.
endef

$(eval $(call GoBinPackage,meshcore-tak-bridge))
$(eval $(call BuildPackage,meshcore-tak-bridge))
