package com.xd.xdial.android;

import java.io.IOException;
import java.util.HashSet;
import java.util.Iterator;
import libbox.Libbox;
import org.json.JSONArray;
import org.json.JSONObject;

final class EmployeeCatalog {
 static final String KEY="android_employee_catalog";
 final JSONObject runtime,settings;
 private final String rawRuntime;
 final JSONArray entries=new JSONArray();
 final HashSet<String> members=new HashSet<>();

 EmployeeCatalog(String library)throws Exception{
  rawRuntime=Libbox.profileLibraryRuntime(library);runtime=new JSONObject(rawRuntime);settings=runtime.optJSONObject(KEY);
  if(settings==null)return;
  String source=settings.getString("source");JSONArray ids=settings.getJSONArray("ids");
  if(source.isEmpty()||ids.length()!=4)return;
  JSONObject owners=new JSONObject(library).getJSONObject("scenarioSources");JSONArray scenes=runtime.optJSONArray("scenarios");
  for(int index=0;scenes!=null&&index<ids.length();index++){
   String id=ids.getString(index);if(!source.equals(owners.optString(id))||!members.add(id))return;
   for(int pos=0;pos<scenes.length();pos++)if(id.equals(scenes.getJSONObject(pos).getString("id"))){entries.put(scenes.getJSONObject(pos));break;}
  }
 }
 boolean available(){return entries.length()==4&&members.contains(settings.optString("preferred"));}
 boolean enabled(){return available()&&settings.optBoolean("enabled");}
 void guardEdit(String candidate)throws Exception{
  if(settings==null)return;
  EmployeeCatalog next=new EmployeeCatalog(candidate);
  if(next.settings==null||!settings.toString().equals(next.settings.toString()))throw new IOException("Catalog metadata changed");
  if(!enabled())return;
  if(!next.enabled()||!members.contains(next.runtime.optString("active_scenario_id"))||
     !runtime.getJSONArray("scenarios").toString().equals(next.runtime.getJSONArray("scenarios").toString())||
     !runtime.optString("region_scenarios").equals(next.runtime.optString("region_scenarios")))throw new IOException("Switch to all scenarios before editing scenarios");
 }
 String selected()throws Exception{
  String id=runtime.optString("active_scenario_id");return !enabled()||members.contains(id)?id:settings.getString("preferred");
 }
 String full()throws Exception{
  String active=selected();return active.equals(runtime.optString("active_scenario_id"))?rawRuntime:new JSONObject(rawRuntime).put("active_scenario_id",active).toString();
 }
 String controllerProfile()throws Exception{
  JSONObject draft=new JSONObject(full());if(!enabled())return draft.toString();
  JSONObject regions=new JSONObject(),all=runtime.optJSONObject("region_scenarios");
  JSONObject defaults=settings.optJSONObject("regions");
  if(all!=null)for(Iterator<String> keys=all.keys();keys.hasNext();){
   String key=keys.next(),region=key.trim().toUpperCase(java.util.Locale.ROOT),target=all.optString(key);
   if(!members.contains(target)&&defaults!=null)target=defaults.optString(region);
   if(members.contains(target))regions.put(region,target);
  }
  return draft.put("scenarios",entries).put("region_scenarios",regions).toString();
 }
 String toggle(String library,boolean enable)throws Exception{
  if(enable&&!available())throw new IOException("Employee catalog unavailable");
  if(settings==null||enable==settings.optBoolean("enabled"))return library;
  if(enable){settings.put("previous",runtime.optString("active_scenario_id"));}
  else{
   String previous=settings.optString("previous");JSONArray all=runtime.optJSONArray("scenarios");
   for(int pos=0;all!=null&&pos<all.length();pos++)if(previous.equals(all.getJSONObject(pos).getString("id")))runtime.put("active_scenario_id",previous);
  }
  settings.put("enabled",enable);runtime.put("active_scenario_id",selected());return Libbox.applyProfileLibraryRuntime(library,runtime.toString());
 }
}
