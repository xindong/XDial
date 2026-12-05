package com.xd.xdial.android;

import android.Manifest;
import android.content.Context;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
import android.location.Location;
import android.os.Build;
import android.os.SystemClock;
import org.json.JSONArray;
import org.json.JSONObject;

final class Places {
 private static final long SECOND=1000000000L;
 private static Location recent;
 private static String previous="";
 private static SharedPreferences preferences(Context context){return context.getSharedPreferences("local-location-scenarios",Context.MODE_PRIVATE);}
 static boolean enabled(Context context){return preferences(context).getBoolean("enabled",false);}
 static synchronized void setEnabled(Context context,boolean enabled){preferences(context).edit().putBoolean("enabled",enabled).apply();if(!enabled)clear();}
 static boolean has(Context context,String id){return preferences(context).contains("place:"+id);}
 static boolean any(Context context){for(String key:preferences(context).getAll().keySet())if(key.startsWith("place:"))return true;return false;}
 static boolean allowed(Context context){return context.checkSelfPermission(Manifest.permission.ACCESS_FINE_LOCATION)==PackageManager.PERMISSION_GRANTED&&(Build.VERSION.SDK_INT<29||context.checkSelfPermission(Manifest.permission.ACCESS_BACKGROUND_LOCATION)==PackageManager.PERMISSION_GRANTED);}
 static boolean fresh(Location location){
  if(location==null||!location.hasAccuracy()||!(location.getAccuracy()>=0&&location.getAccuracy()<=100)||!(Math.abs(location.getLatitude())<=90&&Math.abs(location.getLongitude())<=180))return false;
  long age=SystemClock.elapsedRealtimeNanos()-location.getElapsedRealtimeNanos();return age>=0&&age<=60*SECOND;
 }
 static synchronized void save(Context context,String id,Location location){
  if(id==null||id.isEmpty()||!fresh(location))throw new IllegalArgumentException("Accurate current location required");
  preferences(context).edit().putString("place:"+id,location.getLatitude()+","+location.getLongitude()).apply();if(id.equals(previous))previous="";
 }
 static synchronized void remove(Context context,String id){preferences(context).edit().remove("place:"+id).apply();if(previous.equals(id))previous="";}
 static synchronized void clear(){recent=null;previous="";}
 static synchronized void accept(Location location){if(fresh(location)&&(recent==null||location.getElapsedRealtimeNanos()>=recent.getElapsedRealtimeNanos()))recent=new Location(location);}
 static synchronized String match(Context context,JSONArray choices){
  if(!enabled(context)||!allowed(context)||recent==null||SystemClock.elapsedRealtimeNanos()-recent.getElapsedRealtimeNanos()>=600*SECOND){clear();return "";}
  String nearest="";float closest=Float.POSITIVE_INFINITY;SharedPreferences store=preferences(context);float[] result=new float[1];
  for(int index=0;choices!=null&&index<choices.length();index++){
   JSONObject choice=choices.optJSONObject(index);if(choice==null)continue;String id=choice.optString("id");String point=store.getString("place:"+id,null);if(point==null)continue;
   String[] values=point.split(",",-1);if(values.length!=2)continue;
   try{Location.distanceBetween(recent.getLatitude(),recent.getLongitude(),Double.parseDouble(values[0]),Double.parseDouble(values[1]),result);}catch(IllegalArgumentException invalid){continue;}
   float distance=result[0],accuracy=recent.getAccuracy();
   if(previous.equals(id)&&distance-accuracy<=300)return id;
   if(distance+accuracy<=300&&distance<closest){nearest=id;closest=distance;}
  }
  previous=nearest;return nearest;
 }
}
