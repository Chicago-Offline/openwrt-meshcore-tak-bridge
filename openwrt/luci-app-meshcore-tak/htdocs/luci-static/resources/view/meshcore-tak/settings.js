'use strict';
'require view';
'require form';
'require rpc';
'require poll';
'require network';

var callServiceList = rpc.declare({
	object: 'service',
	method: 'list',
	params: [ 'name' ],
	expect: { '': {} }
});

function bridgeStatus() {
	return L.resolveDefault(callServiceList('meshcore-tak'), {}).then(function (res) {
		var running = false, pid = null;
		try {
			var inst = res['meshcore-tak'].instances;
			for (var k in inst) {
				if (inst[k].running) { running = true; pid = inst[k].pid; }
			}
		} catch (e) { /* service not registered = not running */ }
		return { running: running, pid: pid };
	});
}

function renderStatus(st) {
	var span = E('span', { 'class': st.running ? 'label notice' : 'label warning' },
		st.running ? _('Running') : _('Not running'));
	var txt = st.running && st.pid ? ' ' + _('PID') + ' ' + st.pid : '';
	return E('div', {}, [ span, txt ]);
}

// '', '0', or a Go duration: 500ms / 5m / 72h / 1h30m
function validDuration(v) {
	if (v == null || v === '' || v === '0') return true;
	return /^([0-9]+(\.[0-9]+)?(ns|us|ms|s|m|h))+$/.test(v);
}

return view.extend({
	load: function () {
		return Promise.all([
			network.getDevices(),
			bridgeStatus()
		]);
	},

	render: function (data) {
		var devices = data[0] || [];
		var status  = data[1] || { running: false };
		var m, s, o;

		m = new form.Map('meshcore-tak', _('MeshCore → TAK Bridge'),
			_('Reads a MeshCore companion radio over USB serial and serves Cursor on Target to ATAK / WinTAK clients on the LAN. Mesh contacts become CoT markers. One radio feeds every client on the network.'));

		/* ---- status ------------------------------------------------- */
		s = m.section(form.TypedSection, '_status', _('Status'));
		s.anonymous = true;
		s.cfgsections = function () { return [ '_status' ]; };
		s.render = function () {
			var node = E('div', { 'class': 'cbi-section' }, [
				E('h3', {}, _('Status')),
				E('div', { 'id': 'meshcore_tak_status' }, renderStatus(status))
			]);
			poll.add(function () {
				return bridgeStatus().then(function (st) {
					var el = document.getElementById('meshcore_tak_status');
					if (el) { el.innerHTML = ''; el.appendChild(renderStatus(st)); }
				});
			}, 5);
			return node;
		};

		/* ---- settings ----------------------------------------------- */
		s = m.section(form.NamedSection, 'main', 'bridge', _('Settings'));
		s.addremove = false;
		s.anonymous = true;

		s.tab('general', _('General'));
		s.tab('udp',     _('UDP Multicast'));
		s.tab('markers', _('Markers'));
		s.tab('self',    _('Self Marker'));

		/* --- General --- */
		o = s.taboption('general', form.Flag, 'enabled', _('Enabled'),
			_('Start the bridge at boot. Requires the companion radio to be plugged in and enumerated.'));
		o.rmempty = false;

		o = s.taboption('general', form.Value, 'device', _('Serial device'),
			_('Companion radio serial port. CDC-ACM radios use <code>/dev/ttyACM0</code>; CP210x radios such as Heltec V3 use <code>/dev/ttyUSB0</code>.'));
		o.default = '/dev/ttyACM0';
		o.value('/dev/ttyACM0');
		o.value('/dev/ttyACM1');
		o.value('/dev/ttyUSB0');
		o.value('/dev/ttyUSB1');
		o.rmempty = false;

		o = s.taboption('general', form.Value, 'listen_addr', _('TCP listen address'),
			_('Address for the CoT TCP stream. <code>0.0.0.0</code> serves the whole LAN.'));
		o.datatype = 'ipaddr';
		o.default = '0.0.0.0';

		o = s.taboption('general', form.Value, 'listen_port', _('TCP listen port'),
			_('ATAK clients connect here. The TCP stream is always CoT XML.'));
		o.datatype = 'port';
		o.default = '8087';

		o = s.taboption('general', form.Value, 'poll', _('Contact poll interval'),
			_('How often to re-request the contact list from the radio. Go duration, e.g. <code>60s</code>.'));
		o.default = '60s';
		o.validate = function (sid, v) { return validDuration(v) || _('Expected a duration such as 60s, 5m or 1h'); };

		o = s.taboption('general', form.Value, 'app_name', _('Application name'),
			_('Name this bridge reports to the radio in APP_START.'));
		o.default = 'tak';

		/* --- UDP multicast --- */
		o = s.taboption('udp', form.Value, 'udp', _('Multicast group'),
			_('ATAK listens on the SA group <code>239.2.3.1:6969</code> by default, so a handset just joins the WLAN and markers appear: no server entry, no certificates. Leave empty to use only the TCP listener.'));
		o.default = '239.2.3.1:6969';
		o.placeholder = '239.2.3.1:6969';

		o = s.taboption('udp', form.Value, 'udp_iface', _('Egress interface'),
			_('<strong>Required on a router.</strong> Multicast egress is not chosen automatically and the kernel may send out the WAN, where no ATAK will ever see it. Pick the bridge your clients are on.'));
		o.default = 'br-lan';
		devices.forEach(function (dev) {
			var n = dev.getName();
			if (n && n !== 'lo') o.value(n);
		});
		o.depends({ udp: /.+/ });

		o = s.taboption('udp', form.ListValue, 'udp_format', _('Wire format'),
			_('ATAK 5.x speaks TAK Protocol v1 on the mesh SA port and <strong>silently discards plain XML datagrams</strong> — no error in any log, markers simply never appear. Use XML only for old clients or tcpdump debugging.'));
		o.value('protobuf', _('TAK Protocol v1 (protobuf) — recommended'));
		o.value('xml',      _('CoT XML (legacy)'));
		o.value('both',     _('Both — doubles airtime'));
		o.default = 'protobuf';
		o.depends({ udp: /.+/ });

		o = s.taboption('udp', form.Value, 'udp_ttl', _('Multicast TTL'),
			_('1 = this link only. Raise only if you intend to cross a router.'));
		o.datatype = 'range(1,255)';
		o.default = '1';
		o.depends({ udp: /.+/ });

		o = s.taboption('udp', form.Value, 'udp_interval', _('Sweep interval'),
			_('Full-picture sweep. UDP has no connections, so a handset that joins mid-sweep waits for the next one. Keep well under the 10 minute stale window.'));
		o.default = '60s';
		o.depends({ udp: /.+/ });
		o.validate = function (sid, v) { return validDuration(v) || _('Expected a duration such as 60s or 5m'); };

		o = s.taboption('udp', form.Value, 'udp_pace', _('Inter-datagram delay'),
			_('WiFi multicast is unacknowledged and sent at the lowest basic rate, so an unpaced burst of a few hundred markers drops a large share. 5ms × 313 markers is about 1.6s per sweep.'));
		o.default = '5ms';
		o.depends({ udp: /.+/ });
		o.validate = function (sid, v) { return validDuration(v) || _('Expected a duration such as 5ms'); };

		/* --- Markers --- */
		o = s.taboption('markers', form.ListValue, 'team', _('Team colour'),
			_('ATAK team colour applied to companion (person-carried) nodes.'));
		[ 'White','Yellow','Orange','Magenta','Red','Maroon','Purple','Dark Blue',
		  'Blue','Cyan','Teal','Green','Dark Green','Brown' ].forEach(function (t) {
			o.value(t, _(t));
		});
		o.default = 'Cyan';

		o = s.taboption('markers', form.Value, 'max_age', _('Maximum advert age'),
			_('Hide nodes whose last advert is older than this. <code>0</code> disables the filter. A companion radio carries cached adverts from wherever it last ran, which can be years old and thousands of km away — <code>72h</code> is a good default.'));
		o.default = '0';
		o.placeholder = '72h';
		o.validate = function (sid, v) { return validDuration(v) || _('Expected 0 or a duration such as 72h'); };

		o = s.taboption('markers', form.Value, 'refresh', _('Marker refresh'),
			_('How often each marker is re-sent on the TCP stream. CoT stale time is fixed at 10 minutes, so keep this below that.'));
		o.default = '5m';
		o.validate = function (sid, v) { return validDuration(v) || _('Expected a duration such as 5m'); };

		o = s.taboption('markers', form.Value, 'repeater_icon', _('Repeater icon'),
			_('ATAK iconset path for repeater nodes. Empty uses the built-in radio icon; enter <code>none</code> for the CoT installation icon. Custom iconsets must be installed on each client.'));
		o.optional = true;

		o = s.taboption('markers', form.Value, 'room_icon', _('Room server icon'),
			_('ATAK iconset path for room server nodes. Empty uses the built-in office icon; enter <code>none</code> for the CoT installation icon. Custom iconsets must be installed on each client.'));
		o.optional = true;

		/* --- Self marker --- */
		o = s.taboption('self', form.ListValue, 'self', _('Publish a marker for this router'),
			_('<strong>radio</strong> uses the position the radio reports, which is its last <em>stored advert</em> and <strong>not a live GPS fix</strong>. A node that has not acquired since power-up reports wherever it last ran — possibly another continent. For a Heltec V3 or other radio without GPS, use fixed coordinates.'));
		o.value('off',   _('Off'));
		o.value('fixed', _('Fixed coordinates — correct for a fixed install'));
		o.value('radio', _('From radio advert — may be stale'));
		o.default = 'off';

		o = s.taboption('self', form.Value, 'self_lat', _('Latitude'),
			_('Decimal degrees, e.g. <code>41.885480</code>. The service refuses to start in fixed mode without both coordinates.'));
		o.datatype = 'range(-90,90)';
		o.depends('self', 'fixed');

		o = s.taboption('self', form.Value, 'self_lon', _('Longitude'),
			_('Decimal degrees, e.g. <code>-87.621800</code>.'));
		o.datatype = 'range(-180,180)';
		o.depends('self', 'fixed');

		o = s.taboption('self', form.Value, 'self_callsign', _('Callsign'),
			_('Marker label shown in ATAK. Defaults to the router hostname.'));
		o.optional = true;
		o.depends({ self: 'fixed' });
		o.depends({ self: 'radio' });

		o = s.taboption('self', form.Value, 'self_cot', _('CoT type'),
			_('Cursor on Target type for the self marker. <code>a-f-G-I</code> is a friendly ground installation.'));
		o.default = 'a-f-G-I';
		o.value('a-f-G-I',     _('a-f-G-I — installation'));
		o.value('a-f-G-U-C',   _('a-f-G-U-C — ground unit'));
		o.value('a-f-G-E-S',   _('a-f-G-E-S — sensor'));
		o.depends({ self: 'fixed' });
		o.depends({ self: 'radio' });

		return m.render();
	}
});
