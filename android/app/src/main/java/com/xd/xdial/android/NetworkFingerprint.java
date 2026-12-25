package com.xd.xdial.android;

import android.net.LinkAddress;
import android.net.LinkProperties;
import android.net.RouteInfo;
import java.net.InetAddress;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;

/** Stable identity for the underlay network, excluding mutable link tuning. */
final class NetworkFingerprint {
 private NetworkFingerprint() {}

 static String from(LinkProperties links) {
  if (links == null) return "";
  List<String> addresses=new ArrayList<>();
  for (LinkAddress address:links.getLinkAddresses()) {
   InetAddress value=address.getAddress();
   addresses.add(value.getHostAddress()+"/"+address.getPrefixLength());
  }
  List<String> dns=new ArrayList<>();
  for (InetAddress server:links.getDnsServers()) dns.add(server.getHostAddress());
  List<String> routes=new ArrayList<>();
  for (RouteInfo route:links.getRoutes()) {
   String destination=route.getDestination()==null?"":route.getDestination().toString();
   String gateway=route.getGateway()==null?"":route.getGateway().getHostAddress();
   String iface=route.getInterface()==null?"":route.getInterface();
   routes.add(destination+" via "+gateway+" dev "+iface);
  }
  Collections.sort(addresses);
  Collections.sort(dns);
  Collections.sort(routes);
  return "interface="+safe(links.getInterfaceName())+";addresses="+String.join(",",addresses)
   +";dns="+String.join(",",dns)+";routes="+String.join(",",routes);
 }

 private static String safe(String value){return value==null?"":value;}
}
