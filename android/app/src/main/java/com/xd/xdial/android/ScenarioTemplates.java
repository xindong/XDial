package com.xd.xdial.android;

import java.util.ArrayDeque;
import java.util.HashSet;
import java.util.LinkedHashMap;
import org.json.*;
import libbox.Libbox;

final class ScenarioTemplates {
 enum Kind {
  OVERSEAS("海外","Overseas"), DOMESTIC("国内","Domestic"), DOMESTIC_SS("国内 + SS","Domestic + SS"), BLANK("空白场景","Blank Scenario");
  final String chinese,english;
  Kind(String chinese,String english){this.chinese=chinese;this.english=english;}
 }
 private static final String DIRECT_TEST="xdial-connectivity-direct",OUTBOUND_TEST="xdial-connectivity-anyconnect";
 private final JSONObject profile;
 private final LinkedHashMap<String,JSONObject> lines=new LinkedHashMap<>();
 private String direct="",vpn="",proxy="";

 ScenarioTemplates(String draft)throws JSONException{
  profile=new JSONObject(draft);JSONArray catalog=profile.optJSONArray("lines");
  for(int index=0;catalog!=null&&index<catalog.length();index++){
   JSONObject line=catalog.getJSONObject(index);lines.put(line.getString("id"),line);
  }
  for(JSONObject line:lines.values()){
   String id=line.getString("id");if(id.isEmpty()||!usable(line))continue;
   switch(line.optString("type")){
    case "direct":if(direct.isEmpty())direct=id;break;
    case "vpn":if(vpn.isEmpty())vpn=id;break;
    default:if(proxy.isEmpty())proxy=id;
   }
  }
 }
 private boolean hasLeaf(JSONObject group){
  ArrayDeque<JSONObject> queue=new ArrayDeque<>();queue.add(group);HashSet<String> seen=new HashSet<>();
  while(!queue.isEmpty()){
   JSONObject item=queue.removeFirst();if(!seen.add(item.optString("id")))continue;
   String type=item.optString("type");if(!type.equals("selector")&&!type.equals("urltest"))return true;
   JSONArray members=item.optJSONArray("group_members");
   for(int index=0;members!=null&&index<members.length();index++){JSONObject child=lines.get(members.optString(index));if(child!=null)queue.add(child);}
  }
  return false;
 }
 private static boolean port(JSONObject line,String key,int fallback){int value=line.optInt(key,fallback);return value>0&&value<=65535;}
 private static boolean interval(int seconds){return seconds==0||(seconds>=6&&seconds<=3600);}
 private static boolean anyTLS(JSONObject line){
  if(line.optString("anytls_server").isEmpty()||line.optString("anytls_password").isEmpty()||!port(line,"anytls_port",443)||line.optBoolean("tfo"))return false;
  if(!line.optString("anytls_client_fingerprint").matches("|chrome|firefox|edge|safari|360|qq|ios|android|random|randomized|chrome_(psk|psk_shuffle|padding_psk_shuffle|pq|pq_psk)"))return false;
  JSONArray protocols=line.optJSONArray("anytls_alpn");HashSet<String> seen=new HashSet<>();
  if(protocols!=null&&protocols.length()>8)return false;
  for(int index=0;protocols!=null&&index<protocols.length();index++){
   String value=protocols.optString(index);if(value.isEmpty()||value.getBytes(java.nio.charset.StandardCharsets.UTF_8).length>255||!seen.add(value))return false;
   if(value.codePoints().anyMatch(code->Character.isISOControl(code)||Character.getType(code)==Character.FORMAT))return false;
  }
  int minimum=line.optInt("anytls_min_idle_session");return minimum>=0&&minimum<=64&&interval(line.optInt("anytls_idle_session_timeout"))&&interval(line.optInt("anytls_idle_session_check_interval"));
 }
 private boolean usable(JSONObject line){
  if(!line.optBoolean("enabled")||line.optString("name").trim().isEmpty())return false;
  switch(line.optString("type")){
   case "direct":return true;
   case "vpn":return !line.optString("vpn_server").trim().isEmpty()&&!line.optString("vpn_username").trim().isEmpty()&&!line.optString("vpn_password").isEmpty();
   case "trojan":return !line.optString("trojan_server").trim().isEmpty()&&port(line,"trojan_port",443)&&!line.optString("trojan_password").isEmpty();
   case "ss":case "shadowsocks":return !line.optString("ss_server").trim().isEmpty()&&port(line,"ss_port",8388)&&!line.optString("ss_method","aes-256-gcm").trim().isEmpty()&&!line.optString("ss_password").isEmpty();
   case "vmess":return !line.optString("vmess_server").trim().isEmpty()&&port(line,"vmess_port",443)&&line.optString("vmess_uuid").matches("(?i)[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}");
   case "anytls":return anyTLS(line);
   case "tailscale":return line.optBoolean("tailscale_authenticated");
   case "selector":case "urltest":return hasLeaf(line);
   default:return false;
  }
 }
 boolean available(Kind kind){return !direct.isEmpty()&&(kind==Kind.BLANK||!vpn.isEmpty())&&(kind!=Kind.DOMESTIC_SS||!proxy.isEmpty());}

 private static JSONObject binding(String rule,String line)throws JSONException{return new JSONObject().put("rule_set_id",rule).put("line_id",line);}
 private static void ensureTest(JSONArray rules,String id,String name,String cidr)throws JSONException{
  JSONObject test=new JSONObject().put("id",id).put("name",name).put("enabled",true).put("type","manual").put("cidrs",new JSONArray().put(cidr));
  for(int index=0;index<rules.length();index++)if(id.equals(rules.getJSONObject(index).optString("id"))){rules.put(index,test);return;}
  rules.put(test);
 }
 JSONObject create(Kind kind,String name)throws Exception{
  if(!available(kind))throw new IllegalStateException("Template unavailable");
  JSONObject next=new JSONObject(profile.toString());JSONArray rules=next.optJSONArray("rule_sets");
  if(rules==null){rules=new JSONArray();next.put("rule_sets",rules);}
  ensureTest(rules,DIRECT_TEST,"连接验收 · Direct","1.0.0.1/32");ensureTest(rules,OUTBOUND_TEST,"连接验收 · 非 Direct 出口","1.1.1.1/32");
  JSONObject create=new JSONObject().put("action","create").put("name",name).put("line_id",direct);
  next=new JSONObject(Libbox.editScenario(next.toString(),create.toString()));
  JSONArray scenes=next.getJSONArray("scenarios");scenes.getJSONObject(scenes.length()-1).put("bindings",bindings(kind,rules));return next;
 }
 JSONArray bindings(Kind kind,JSONArray rules)throws JSONException{
  JSONArray result=new JSONArray().put(binding(DIRECT_TEST,direct));if(kind==Kind.BLANK)return result;
  String remote="";JSONArray ordinary=new JSONArray();
  for(int index=0;index<rules.length();index++){
   JSONObject rule=rules.getJSONObject(index);String id=rule.getString("id");
   if(!rule.optBoolean("enabled")||id.equals(DIRECT_TEST)||id.equals(OUTBOUND_TEST))continue;
   if(rule.optString("type").equals("manual"))ordinary.put(binding(id,vpn));
   else if(remote.isEmpty()&&rule.optString("type").equals("url"))remote=id;
  }
  if(kind!=Kind.OVERSEAS&&!remote.isEmpty())ordinary.put(binding(remote,kind==Kind.DOMESTIC_SS?proxy:vpn));
  for(int index=0;index<ordinary.length();index++){
   String target=ordinary.getJSONObject(index).getString("line_id");JSONObject line=lines.get(target);
   if(line.optString("type").equals("tailscale")&&line.optString("tailscale_exit_node").trim().isEmpty())continue;
   result.put(binding(OUTBOUND_TEST,target));break;
  }
  for(int index=0;index<ordinary.length();index++)result.put(ordinary.getJSONObject(index));return result;
 }
}
