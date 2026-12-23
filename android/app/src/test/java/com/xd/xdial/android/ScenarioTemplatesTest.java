package com.xd.xdial.android;

import org.json.JSONArray;
import org.json.JSONObject;

import org.junit.Test;

public final class ScenarioTemplatesTest {
 private static void check(boolean condition,String event){if(!condition)throw new AssertionError(event);}
 private static JSONObject url(String id,String address)throws Exception{return new JSONObject().put("id",id).put("type","url").put("enabled",true).put("url",address);}
 private static JSONObject line(String id,String type)throws Exception{return new JSONObject().put("id",id).put("name",id).put("type",type).put("enabled",true);}
 private static String route(JSONArray bindings)throws Exception{
  StringBuilder text=new StringBuilder();
  for(int index=0;index<bindings.length();index++){JSONObject item=bindings.getJSONObject(index);text.append(item.getString("rule_set_id")).append('>').append(item.getString("line_id")).append(' ');}
  return text.toString().trim();
 }
 @Test
 public void routesChinaListsAndChoosesUsableDefaults()throws Exception{
  String[] china={"https://e.test/geosite-cn.srs","https://e.test/a/geoip-cn.srs?v=1","https://e.test/geo/geosite/cn.srs","https://e.test/china_ip_list.txt","https://e.test/accelerated-domains.china.conf","https://e.test/chnroutes2.txt"};
  String[] other={"https://e.test/geosite/geolocation-!cn.srs","https://e.test/geosite/geolocation-%21cn.srs","mailto:cn","https://e.test/a b/cn.srs","https://e.test/geosite-geolocation-not-cn.srs","https://e.test/restricted.srs","https://e.test/cnn.srs","https://cn.e.test/rules.srs",""};
  for(String address:china)check(ScenarioTemplates.isChinaList(url("r",address)),"China list: "+address);
  for(String address:other)check(!ScenarioTemplates.isChinaList(url("r",address)),"not a China list: "+address);

  check(!ScenarioTemplates.isChinaList(url("r",china[0]).put("invert",true)),"an inverted China list matches the rest");

  JSONArray lines=new JSONArray().put(line("direct","direct")).put(line("office","vpn").put("vpn_server","vpn.example").put("vpn_username","user").put("vpn_password","secret")).put(line("proxy","trojan"));
  String draft=new JSONObject().put("lines",lines).toString();
  ScenarioTemplates templates=new ScenarioTemplates(draft,value->true,id->true);
  JSONObject intranet=new JSONObject().put("id","intranet").put("type","manual").put("enabled",true);
  JSONArray preset=new JSONArray().put(intranet).put(url("sites","https://e.test/geosite-cn.srs")).put(url("overseas","https://e.test/geolocation-!cn.srs")).put(url("ips","https://e.test/geoip-cn.srs"));
  String tests="xdial-connectivity-direct>direct xdial-connectivity-anyconnect>";

  check(route(templates.bindings(ScenarioTemplates.Kind.DOMESTIC,preset)).equals(tests+"office intranet>office sites>direct overseas>office ips>direct"),"China lists go Direct");
  check(templates.defaultLine(ScenarioTemplates.Kind.DOMESTIC,preset).equals("office"),"the rest uses the VPN");
  check(route(templates.bindings(ScenarioTemplates.Kind.DOMESTIC_SS,preset)).equals(tests+"office intranet>office sites>direct overseas>proxy ips>direct"),"China lists go Direct beside a proxy");
  check(templates.defaultLine(ScenarioTemplates.Kind.DOMESTIC_SS,preset).equals("proxy"),"the rest uses the proxy");
  check(route(templates.bindings(ScenarioTemplates.Kind.OVERSEAS,preset)).equals(tests+"office intranet>office"),"overseas template unchanged");
  check(templates.defaultLine(ScenarioTemplates.Kind.OVERSEAS,preset).equals("direct"),"overseas default unchanged");

  JSONArray blocked=new JSONArray().put(url("restricted","https://e.test/restricted.srs")).put(url("more","https://e.test/more.srs"));
  check(route(templates.bindings(ScenarioTemplates.Kind.DOMESTIC,blocked)).equals(tests+"office restricted>office"),"without China lists the first remote rule still uses the VPN");
  check(templates.defaultLine(ScenarioTemplates.Kind.DOMESTIC,blocked).equals("direct"),"and the rest stays Direct");

  // The outbound acceptance rule must not test Direct, and a Tailscale line
  // without an exit node cannot carry the default.
  JSONArray onlyChina=new JSONArray().put(url("sites","https://e.test/geosite-cn.srs")).put(url("overseas","https://e.test/geolocation-!cn.srs"));
  check(route(templates.bindings(ScenarioTemplates.Kind.DOMESTIC,onlyChina)).equals(tests+"office sites>direct overseas>office"),"acceptance skips Direct");
  JSONArray alone=new JSONArray().put(url("sites","https://e.test/geosite-cn.srs"));
  check(route(templates.bindings(ScenarioTemplates.Kind.DOMESTIC,alone)).equals(tests+"office sites>direct"),"acceptance tests the default when every rule is Direct");
  JSONArray inverted=new JSONArray().put(url("outside","https://e.test/geosite-cn.srs").put("invert",true));
  check(route(templates.bindings(ScenarioTemplates.Kind.DOMESTIC,inverted)).equals(tests+"office outside>office"),"an inverted China list uses the VPN");
  check(templates.defaultLine(ScenarioTemplates.Kind.DOMESTIC,inverted).equals("direct"),"and the rest stays Direct");
  lines.put(2,line("mesh","tailscale"));
  ScenarioTemplates mesh=new ScenarioTemplates(new JSONObject().put("lines",lines).toString(),value->true,id->true);
  check(mesh.defaultLine(ScenarioTemplates.Kind.DOMESTIC_SS,preset).equals("direct"),"no exit node, no default");
 }
}
